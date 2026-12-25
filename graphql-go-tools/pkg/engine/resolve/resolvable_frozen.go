package resolve

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strconv"

	"github.com/pkg/errors"
	"github.com/tidwall/gjson"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/errorcodes"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/fastjsonext"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafebytes"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/pool"
)

// ResolveFrozen resolves a GraphQL response directly from a pointer-free FrozenResponse.
func (r *Resolvable) ResolveFrozen(ctx context.Context, frozen *FrozenResponse, fetchTree *FetchTreeNode, out io.Writer) error {
	if r.rows.plan != nil {
		defer r.rows.release()
	}
	r.frozen = frozen
	r.currentFrozenFieldInfo = nil
	defer func() {
		r.frozen = nil
		r.currentFrozenFieldInfo = nil
	}()

	r.out = out
	r.enableRender = false
	r.printErr = nil
	r.authorizationError = nil

	if r.ctx.ExecutionOptions.SkipLoader {
		r.printBytes(lBrace)
		r.printBytes(quote)
		r.printBytes(literalData)
		r.printBytes(quote)
		r.printBytes(colon)
		r.printBytes(null)
		if r.hasExtensions() {
			r.printBytes(comma)
			r.printErr = r.printExtensions(ctx, fetchTree)
		}
		r.printBytes(rBrace)
		return r.printErr
	}

	if buf, ok := out.(*bytes.Buffer); ok {
		// Append after any unread prefix, then adopt the result. If append
		// grew the slice, writing it back would allocate and copy it again.
		if response := r.appendFastResponse(buf.Bytes(), frozen); response != nil {
			*buf = *bytes.NewBuffer(response)
			r.wroteData = true
			return nil
		}
	}

	r.separateObjects()
	r.skipAddingNullErrors = r.hasErrors() && !r.hasData()

	if r.authorization.preFetchEnabled() {
		r.unreachedAuthWalk = true
	}

	hasErrors := r.walkFrozenObject(frozen.Root, r.data)
	r.unreachedAuthWalk = false
	if r.authorizationError != nil {
		return r.authorizationError
	}
	r.printBytes(lBrace)
	if r.hasErrors() {
		r.printErrors()
	}

	if hasErrors {
		r.printBytes(quote)
		r.printBytes(literalData)
		r.printBytes(quote)
		r.printBytes(colon)
		r.printBytes(null)
	} else {
		r.printFrozenData(frozen.Root)
	}
	if r.hasExtensions() {
		r.printBytes(comma)
		r.printErr = r.printExtensions(ctx, fetchTree)
	}

	if r.deferMode {
		if hasErrors {
			r.data = astjson.NullValue
		}
		r.pendingDefers = r.liveChildDescriptors(0)
		if len(r.pendingDefers) > 0 {
			r.printPendingEntries(r.pendingDefers)
			r.printHasNext(true)
		}
	}

	r.printBytes(rBrace)
	return r.printErr
}

// ResolveFrozenNode resolves a standalone FrozenResponse subtree (e.g., for
// GraphQLVariableResolveRenderer entity representation rendering).
func (r *Resolvable) ResolveFrozenNode(frozen *FrozenResponse, data *astjson.Value, out io.Writer) error {
	r.frozen = frozen
	r.currentFrozenFieldInfo = nil
	defer func() {
		r.frozen = nil
		r.currentFrozenFieldInfo = nil
	}()

	r.out = out
	r.enableRender = false
	r.printErr = nil
	r.authorizationError = nil
	r.errors = nil

	// Variable rendering starts at depth one, so even the outer object
	// needs braces. Preserve the write sequence for arbitrary writers.
	switch out.(type) {
	case *bytes.Buffer, *arena.Buffer:
		if r.depth == 1 && r.fastEligible(frozen) {
			clear(r.rendered)
			if rendered := r.appendFastNode(r.marshalBuf[:0], &frozen.Nodes[frozen.Root-1], data); rendered != nil {
				return r.writeVariable(out, rendered)
			}
		}
	}

	// The walk changes the data for null propagation, but the response still needs it.
	data = astjson.DeepCopy(r.astjsonArena, data)
	hasErrors := r.walkFrozenNode(frozen.Root, data)
	if hasErrors {
		return fmt.Errorf("error resolving node")
	}

	r.enableRender = true
	hasErrors = r.walkFrozenNode(frozen.Root, data)
	if hasErrors {
		return fmt.Errorf("error resolving node: %w", r.printErr)
	}
	return r.printErr
}

func (r *Resolvable) writeVariable(out io.Writer, rendered []byte) error {
	if cap(rendered) <= maxRetainedResponseSize {
		r.marshalBuf = rendered
	}
	_, err := out.Write(rendered)
	return err
}

// ResolveFrozenDeferBatch renders an incremental @defer batch from a FrozenResponse.
func (r *Resolvable) ResolveFrozenDeferBatch(frozen *FrozenResponse, out io.Writer, outstanding *int64) (liveChildren map[int]DeferDescriptor, err error) {
	r.frozen = frozen
	r.currentFrozenFieldInfo = nil
	defer func() {
		r.frozen = nil
		r.currentFrozenFieldInfo = nil
	}()

	r.out = out
	r.printErr = nil
	r.authorizationError = nil

	r.enableRender = false
	r.deferMode = true
	r.enableDeferRender = false
	r.deferIncrementalItemWritten = false
	r.deferItemDataNull = false

	_ = r.walkFrozenObject(frozen.Root, r.data)
	if r.authorizationError != nil {
		r.addError(r.authorizationError.Error(), nil)
		r.authorizationError = nil
		r.deferItemDataNull = true
	}

	shouldSkipIncremental := r.deferItemDataNull

	var incrementalItems []byte
	if !shouldSkipIncremental {
		savedOut := r.out
		scratch := arena.NewArenaBuffer(r.astjsonArena)
		r.out = scratch

		r.enableRender = true
		r.deferIncrementalItemWritten = false
		r.enableDeferRender = false

		_ = r.walkFrozenObject(frozen.Root, r.data)

		r.out = savedOut
		if r.printErr != nil {
			r.addError(r.printErr.Error(), nil)
			r.printErr = nil
			shouldSkipIncremental = true
		} else {
			incrementalItems = scratch.Bytes()
		}
	}

	// Rendering into scratch can outlive the request. Check before writing
	// any part of the frame to the response writer.
	if err := deferRequestErr(r.ctx.ctx); err != nil {
		return nil, err
	}

	liveChildren = r.liveChildDescriptors(r.currentDefer.ID)

	*outstanding += int64(len(liveChildren)) - 1
	isLast := *outstanding == 0

	r.printBytes(lBrace)

	if !shouldSkipIncremental {
		r.printBytes(quote)
		r.printBytes(literalIncremental)
		r.printBytes(quote)
		r.printBytes(colon)
		r.printBytes(lBrack)
		r.printBytes(incrementalItems)
		r.printBytes(rBrack)
		r.printBytes(comma)
	}

	r.renderCompleted(shouldSkipIncremental && r.hasErrors(), r.currentDefer.ID)
	r.printPendingEntries(liveChildren)
	r.printHasNext(!isLast)
	r.printBytes(rBrace)

	return liveChildren, r.printErr
}

func (r *Resolvable) printFrozenData(root NodeRef) {
	r.printBytes(quote)
	r.printBytes(literalData)
	r.printBytes(quote)
	r.printBytes(colon)
	r.printBytes(lBrace)
	r.enableRender = true
	_ = r.walkFrozenObject(root, r.data)
	r.enableRender = false
	r.printBytes(rBrace)
	r.wroteData = true
}

func (r *Resolvable) getByFrozenPath(v *astjson.Value, path ListRef) *astjson.Value {
	if path.Len == 0 || v == nil {
		return v
	}
	f := r.frozen
	if path.Len == 1 {
		name := f.Str(f.PathSegs[path.Off])
		if v.Type() == astjson.TypeObject {
			return v.GetObject().Get(name) // cheaper than the path walk of Value.Get
		}
		return v.Get(name)
	}
	cur := v
	for i := uint32(0); i < path.Len; i++ {
		cur = cur.Get(f.Str(f.PathSegs[path.Off+i]))
		if cur == nil {
			return nil
		}
	}
	return cur
}

func (r *Resolvable) setNullByFrozenPath(parent *astjson.Value, path ListRef) {
	if path.Len == 0 {
		return
	}
	f := r.frozen
	if path.Len == 1 {
		astjson.SetNull(r.astjsonArena, parent, f.Str(f.PathSegs[path.Off]))
		return
	}
	r.pathScratch = r.pathScratch[:0]
	for i := uint32(0); i < path.Len; i++ {
		r.pathScratch = append(r.pathScratch, f.Str(f.PathSegs[path.Off+i]))
	}
	astjson.SetNull(r.astjsonArena, parent, r.pathScratch...)
}

func (r *Resolvable) frozenPathSlice(path ListRef) []string {
	if path.Len == 0 {
		return nil
	}
	f := r.frozen
	out := make([]string, path.Len)
	for i := uint32(0); i < path.Len; i++ {
		out[i] = f.Str(f.PathSegs[path.Off+i])
	}
	return out
}

func (r *Resolvable) pushFrozenPath(path ListRef) {
	r.depth++
	f := r.frozen
	for i := uint32(0); i < path.Len; i++ {
		r.path = append(r.path, fastjsonext.PathElement{
			Name: f.Str(f.PathSegs[path.Off+i]),
		})
	}
}

func (r *Resolvable) popFrozenPath(path ListRef) {
	r.path = r.path[:len(r.path)-int(path.Len)]
	r.depth--
}

func (r *Resolvable) walkFrozenNode(ref NodeRef, value *astjson.Value) bool {
	if r.authorizationError != nil || ref == 0 {
		return r.authorizationError != nil
	}
	n := &r.frozen.Nodes[ref-1]
	switch NodeKind(n.Kind) {
	case NodeKindObject:
		return r.walkFrozenObject(ref, value)
	case NodeKindArray:
		return r.walkFrozenArray(n, value)
	case NodeKindNull:
		return r.walkNull()
	case NodeKindString:
		return r.walkFrozenString(n, value)
	case NodeKindStaticString:
		return r.walkFrozenStaticString(n)
	case NodeKindBoolean:
		return r.walkFrozenBoolean(n, value)
	case NodeKindInteger:
		return r.walkFrozenInteger(n, value)
	case NodeKindFloat:
		return r.walkFrozenFloat(n, value)
	case NodeKindBigInt:
		return r.walkFrozenBigInt(n, value)
	case NodeKindScalar:
		return r.walkFrozenScalar(n, value)
	case NodeKindEmptyObject:
		return r.walkEmptyObject(nil)
	case NodeKindEmptyArray:
		return r.walkEmptyArray(nil)
	case NodeKindCustom:
		return r.walkFrozenCustom(n, value)
	case NodeKindEnum:
		return r.walkFrozenEnum(n, value)
	default:
		return false
	}
}

// walkFrozenObject and the three functions after it are one walk. Each undoes what it pushed without defer,
// because Go cannot inline that many deferred calls, and this runs for every object of a response.
func (r *Resolvable) walkFrozenObject(ref NodeRef, parent *astjson.Value) (hasError bool) {
	f := r.frozen
	obj := &f.Nodes[ref-1]
	meta := f.ObjectMeta(obj.Ext)
	objTypeName := f.Str(meta.TypeName)

	if obj.Flags&frozenFlagUnresolvable != 0 {
		if !r.render() {
			fieldName := ""
			if obj.Path.Len > 0 {
				fieldName = f.Str(f.PathSegs[obj.Path.Off+obj.Path.Len-1])
			}
			r.addError(fmt.Sprintf("Unable to resolve field '%s' of abstract type '%s': no runtime types are able to provide the requested fields.", fieldName, objTypeName), r.frozenPathSlice(obj.Path))
		}
		return r.err()
	}

	r.enclosingTypeNames = append(r.enclosingTypeNames, objTypeName)
	hasError = r.walkFrozenObjectValue(obj, meta, objTypeName, parent)
	r.enclosingTypeNames = r.enclosingTypeNames[:len(r.enclosingTypeNames)-1]
	return hasError
}

func (r *Resolvable) walkFrozenObjectValue(obj *FrozenNode, meta *FrozenObjectMeta, objTypeName string, parent *astjson.Value) (hasError bool) {
	value := r.getByFrozenPath(parent, obj.Path)
	if value == nil || value.Type() == astjson.TypeNull {
		if r.unreachedAuthWalk {
			r.pushFrozenPath(obj.Path)
			r.walkFrozenUnreachedFields(obj)
			r.popFrozenPath(obj.Path)
			if r.inUnreachedSubtree {
				return false
			}
		}
		if obj.Flags&frozenFlagNullable != 0 {
			return r.walkNull()
		}
		r.addNonNullableFieldError(r.frozenPathSlice(obj.Path), parent)
		return r.err()
	}

	r.pushFrozenPath(obj.Path)
	hasError = r.walkFrozenObjectOfType(obj, meta, objTypeName, value, parent)
	r.popFrozenPath(obj.Path)
	return hasError
}

func (r *Resolvable) walkFrozenObjectOfType(obj *FrozenNode, meta *FrozenObjectMeta, objTypeName string, value, parent *astjson.Value) (hasError bool) {
	f := r.frozen
	isRoot := r.depth < 2

	if value.Type() != astjson.TypeObject {
		r.addError("Object cannot represent non-object value.", r.frozenPathSlice(obj.Path))
		return r.err()
	}

	typeName := value.GetStringBytes("__typename")
	if typeName == nil && obj.Flags&frozenFlagIsAbstract != 0 {
		if !r.render() {
			if r.options.ApolloCompatibilityValueCompletionInExtensions {
				r.addValueCompletion(fmt.Sprintf("Invalid __typename found for object at %s.", r.pathLastElementDescription(objTypeName)), errorcodes.InvalidGraphql)
			} else {
				r.addErrorWithCode(fmt.Sprintf("Subgraph '%s' returned an invalid value for __typename field.", f.Str(meta.SourceName)), errorcodes.InvalidGraphql)
			}
			if obj.Flags&frozenFlagNullable == 0 {
				return r.err()
			}
			return false
		}
		return r.walkNull()
	}

	if typeName != nil && f.hasPossibleTypes(obj, meta) {
		runtimeTypeName := unsafebytes.BytesToString(typeName)
		if !f.isPossibleType(obj, meta, runtimeTypeName) {
			if !r.render() {
				if r.options.ApolloCompatibilityValueCompletionInExtensions {
					r.addValueCompletion(fmt.Sprintf("Invalid __typename found for object at %s.", r.pathLastElementDescription(objTypeName)), errorcodes.InvalidGraphql)
				} else if f.isInaccessibleType(meta, runtimeTypeName) {
					r.addErrorWithCode(fmt.Sprintf("Subgraph '%s' returned an invalid value for __typename field.", f.Str(meta.SourceName)), errorcodes.InvalidGraphql)
				} else {
					r.addErrorWithCode(fmt.Sprintf("Subgraph '%s' returned invalid value '%s' for __typename field.", f.Str(meta.SourceName), string(typeName)), errorcodes.InvalidGraphql)
				}
				if obj.Flags&frozenFlagNullable == 0 {
					return r.err()
				}
				return false
			}
			return r.walkNull()
		}
	}

	if r.render() && r.options.EnableCostControl {
		r.recordFrozenObjectTypeStats(obj, objTypeName, typeName)
	}

	if r.render() && !isRoot {
		r.printBytes(lBrace)
	}

	r.typeNames = append(r.typeNames, typeName)
	hasError = r.walkFrozenObjectFields(obj, value, parent, isRoot)
	r.typeNames = r.typeNames[:len(r.typeNames)-1]
	return hasError
}

func (r *Resolvable) walkFrozenObjectFields(obj *FrozenNode, value, parent *astjson.Value, isRoot bool) (hasError bool) {
	if !r.deferMode {
		if r.walkFrozenFields(obj, value, parent, walkFieldsFilter{}) {
			return true
		}
		if r.render() && !isRoot {
			r.printBytes(rBrace)
		}
		return false
	}

	renderFields, passThroughFields := r.collectFrozenDeferFields(obj)

	if len(renderFields) > 0 {
		startedRender := false

		if !r.enableDeferRender {
			r.enableDeferRender = true
			startedRender = true

			if r.enableRender && r.deferIncrementalItemWritten {
				r.printBytes(comma)
			}

			if r.currentDefer != nil {
				r.printDeferEnvelopeOpen()
			}
		}

		hasErrors := r.walkFrozenFields(obj, value, parent, walkFieldsFilter{renderFields: renderFields, passThrough: false, enabled: true})

		if startedRender {
			if r.currentDefer != nil {
				if !r.enableRender && hasErrors {
					r.deferItemDataNull = true
				}
				r.printDeferEnvelopeClose()
				r.deferIncrementalItemWritten = true
			}
			r.enableDeferRender = false
		}

		if hasErrors {
			return true
		}
	}

	if r.currentDefer != nil && len(passThroughFields) > 0 {
		if r.walkFrozenFields(obj, value, parent, walkFieldsFilter{passThroughFields: passThroughFields, passThrough: true, enabled: true}) {
			return true
		}
	}

	if r.render() && !isRoot {
		r.printBytes(rBrace)
	}
	return false
}

func (r *Resolvable) collectFrozenDeferFields(obj *FrozenNode) (renderFields map[int]struct{}, passThroughFields map[int]struct{}) {
	renderFields = make(map[int]struct{})
	passThroughFields = make(map[int]struct{})

	fields := r.frozen.Fields[obj.A : obj.A+obj.B]
	for i := range fields {
		field := &fields[i]
		if r.shouldSkipFrozenField(field) {
			continue
		}
		deliveryScope, visible := r.frozenFieldDeferScope(field)
		if !visible {
			continue
		}

		if r.currentDefer == nil {
			// the initial response has the fields that are not deferred
			if deliveryScope == 0 {
				renderFields[i] = struct{}{}
			}
			continue
		}

		if deliveryScope == r.currentDefer.ID {
			renderFields[i] = struct{}{}
			continue
		}

		// other fields can still contain fields of the current part
		if deliveryScope != 0 && !r.isEffectiveDeferAncestor(deliveryScope, r.effectiveDeferParentScope(r.currentDefer.ID)) {
			continue
		}
		if r.frozenFieldNodeKindAllowsSeek(field) {
			passThroughFields[i] = struct{}{}
		}
	}
	return
}

// frozenFieldDeferScope returns the part of the response that delivers the field, 0 for the initial one.
func (r *Resolvable) frozenFieldDeferScope(field *FrozenField) (deliveryScope int, visible bool) {
	if field.ConditionIdx == 0 {
		return r.effectiveDeferScopeForID(int(field.DeferID))
	}
	guards := r.frozenSelectionGuards(field)
	if len(guards) == 0 {
		return r.effectiveDeferScopeForID(int(field.DeferID))
	}
	// The initial response wins no matter where its occurrence stands, and then a part around the current one,
	// so a later part never repeats a field that the client already has.
	mask := r.activeConditionMask()
	for i := range guards {
		if !r.frozenGuardMatches(&guards[i], mask) {
			continue
		}
		scope, ok := r.effectiveDeferScopeForID(int(guards[i].DeferID))
		if !ok {
			continue
		}
		if scope == 0 {
			return 0, true
		}
		if !visible || r.currentDefer != nil && r.deferScopeRank(scope) > r.deferScopeRank(deliveryScope) {
			deliveryScope, visible = scope, true
		}
	}
	return deliveryScope, visible
}

// deferScopeRank orders the parts that select a field, as seen from the current part.
func (r *Resolvable) deferScopeRank(scope int) int {
	switch {
	case r.isEffectiveDeferAncestor(scope, r.effectiveDeferParentScope(r.currentDefer.ID)):
		return 2
	case scope == r.currentDefer.ID:
		return 1
	}
	return 0
}

func (r *Resolvable) frozenSelectionGuards(field *FrozenField) []FrozenSelectionGuard {
	guards := r.frozen.FieldConditions[field.ConditionIdx-1].Guards
	return r.frozen.SelectionGuards[guards.Off : guards.Off+guards.Len]
}

func (r *Resolvable) frozenGuardMatches(guard *FrozenSelectionGuard, mask ConditionMask) bool {
	if !mask.IsTrue(guard.ConditionID) {
		return false
	}
	return guard.ParentChecks.Len == 0 || r.frozenParentChecksMatch(guard.ParentChecks)
}

// shouldSkipFrozenField reports whether @skip, @include or a type condition leaves the field out.
func (r *Resolvable) shouldSkipFrozenField(field *FrozenField) bool {
	if field.ConditionIdx == 0 {
		return r.shouldSkipFrozenFieldByTypeCondition(field)
	}
	mask := r.activeConditionMask()
	if guards := r.frozenSelectionGuards(field); len(guards) > 0 {
		if field.Flags&frozenFieldFlagHasTypeCondition != 0 && r.skipFrozenFieldOnTypeNames(field.OnTypeNames) {
			return true
		}
		for i := range guards {
			if r.frozenGuardMatches(&guards[i], mask) {
				return false
			}
		}
		return true
	}
	if id := r.frozen.FieldConditions[field.ConditionIdx-1].ConditionID; !mask.IsTrue(id) {
		return true
	}
	return r.shouldSkipFrozenFieldByTypeCondition(field)
}

func (r *Resolvable) frozenFieldNodeKindAllowsSeek(field *FrozenField) bool {
	valNode := r.frozen.Node(field.Value)
	if valNode == nil {
		return false
	}
	kind := NodeKind(valNode.Kind)
	if kind != NodeKindObject {
		if kind != NodeKindArray {
			return false
		}
		itemNode := r.frozen.Node(NodeRef(valNode.A))
		if itemNode == nil || NodeKind(itemNode.Kind) != NodeKindObject {
			return false
		}
	}
	return true
}

func (r *Resolvable) walkFrozenFields(obj *FrozenNode, value *astjson.Value, parent *astjson.Value, filter walkFieldsFilter) (hasErrors bool) {
	f := r.frozen
	if order := f.Objects[obj.Ext-1].FieldOrder; order.Len != 0 {
		return r.walkFrozenFieldsInOrder(obj, order, value, parent, filter)
	}
	fields := f.Fields[obj.A : obj.A+obj.B]
	addComma := false
	rendering := r.render()

	for i := range fields {
		field := &fields[i]
		if filter.enabled {
			if !filter.selects(i) {
				continue
			}
		} else {
			if (field.ConditionIdx != 0 || field.ParentOnTypeNames.Len != 0 || field.Flags&frozenFieldFlagHasTypeCondition != 0) && r.shouldSkipFrozenField(field) {
				continue
			}
		}
		if done, hasError := r.walkFrozenField(obj, uint32(i), value, parent, rendering, &addComma); done {
			return hasError
		}
	}
	return false
}

// walkFrozenFieldsInOrder writes each response key where its first selected occurrence stands.
func (r *Resolvable) walkFrozenFieldsInOrder(obj *FrozenNode, order ListRef, value *astjson.Value, parent *astjson.Value, filter walkFieldsFilter) (hasErrors bool) {
	f := r.frozen
	mask := r.activeConditionMask()
	addComma := false
	rendering := r.render()
	var emittedStack [64]bool
	emitted := emittedStack[:]
	if int(obj.B) > len(emitted) {
		emitted = make([]bool, obj.B)
	}

	for _, occ := range f.FieldOccurrences[order.Off : order.Off+order.Len] {
		if emitted[occ.FieldIndex] {
			continue
		}
		if !mask.IsTrue(occ.ConditionID) {
			continue
		}
		if occ.ParentTypeNames.Len != 0 && !r.frozenParentTypeNamesMatch(occ.ParentTypeNames) {
			continue
		}
		if occ.HasTypeCondition && r.skipFrozenFieldOnTypeNames(occ.OnTypeNames) {
			continue
		}
		if filter.enabled {
			scope, visible := r.effectiveDeferScopeForID(int(occ.DeferID))
			if !visible || !filter.selects(int(occ.FieldIndex)) {
				continue
			}
			if !filter.passThrough {
				currentScope := 0
				if r.currentDefer != nil {
					currentScope = r.currentDefer.ID
				}
				if scope != currentScope {
					continue
				}
			}
		} else if r.shouldSkipFrozenField(&f.Fields[obj.A+occ.FieldIndex]) {
			continue
		}
		emitted[occ.FieldIndex] = true
		if done, hasError := r.walkFrozenField(obj, occ.FieldIndex, value, parent, rendering, &addComma); done {
			return hasError
		}
	}
	return false
}

// walkFrozenField reports with done that the walk of the object is over.
func (r *Resolvable) walkFrozenField(obj *FrozenNode, i uint32, value *astjson.Value, parent *astjson.Value, rendering bool, addComma *bool) (done, hasError bool) {
	f := r.frozen
	field := &f.Fields[obj.A+i]
	valNode := f.Node(field.Value)

	if !rendering {
		skip := r.authorizeFrozenField(value, field, valNode)
		if skip {
			if valNode != nil && valNode.Flags&frozenFlagNullable != 0 {
				if target := r.getByFrozenPath(value, valNode.Path); target != nil {
					r.setNullByFrozenPath(value, valNode.Path)
				}
				return false, false
			} else if obj.Flags&frozenFlagNullable != 0 && obj.Path.Len > 0 {
				r.setNullByFrozenPath(parent, obj.Path)
				return true, false
			}
			return true, true
		}
	}

	if rendering {
		if *addComma {
			r.printBytes(comma)
		}
		*addComma = true
		r.printBytes(quote)
		r.printBytes(f.Slice(field.Name))
		r.printBytes(quote)
		r.printBytes(colon)
		if r.options.EnableCostControl {
			r.recordFrozenFieldReached(value, obj.A+i, field, valNode)
		}
		if r.frozenFieldHasDenyDecision(value, field) {
			// Explicitly render null for denied nullable fields even when
			// valNode has an empty path (where setNullByFrozenPath is a no-op).
			r.printBytes(null)
			return false, false
		}
	}

	r.currentFrozenFieldInfo = f.FieldInfo(field.InfoIdx)
	if !r.walkFrozenNode(field.Value, value) {
		return false, false
	}
	if rendering {
		r.printBytes(null)
		nullable := obj.Flags&frozenFlagNullable != 0
		return !nullable, !nullable
	}
	if obj.Flags&frozenFlagNullable != 0 && obj.Path.Len > 0 {
		r.setNullByFrozenPath(parent, obj.Path)
		return true, false
	}
	return true, true
}

func (r *Resolvable) shouldSkipFrozenFieldByTypeCondition(field *FrozenField) bool {
	if field.ParentOnTypeNames.Len != 0 && !r.frozenParentTypeNamesMatch(field.ParentOnTypeNames) {
		return true
	}
	if field.Flags&frozenFieldFlagHasTypeCondition != 0 && r.skipFrozenFieldOnTypeNames(field.OnTypeNames) {
		return true
	}
	return false
}

func (r *Resolvable) frozenParentTypeNamesMatch(groups ListRef) bool {
	for _, group := range r.frozen.ParentGroups[groups.Off : groups.Off+groups.Len] {
		if r.frozenParentChecksMatch(group.Checks) {
			return true
		}
	}
	return false
}

func (r *Resolvable) frozenParentChecksMatch(list ListRef) bool {
	for _, check := range r.frozen.ParentChecks[list.Off : list.Off+list.Len] {
		typeName := r.typeNames[len(r.typeNames)-1-int(check.Depth)]
		if typeName == nil || !r.frozenTypeNamesContain(check.Names, typeName) {
			return false
		}
	}
	return true
}

func (r *Resolvable) frozenTypeNamesContain(names ListRef, typeName []byte) bool {
	f := r.frozen
	for _, name := range f.TypeNameRefs[names.Off : names.Off+names.Len] {
		if bytes.Equal(typeName, f.Slice(name)) {
			return true
		}
	}
	return false
}

func (r *Resolvable) skipFrozenFieldOnTypeNames(names ListRef) bool {
	return r.frozen.skipOnTypeNames(names, r.typeNames[len(r.typeNames)-1])
}

func (f *FrozenResponse) skipOnTypeNames(names ListRef, typeName []byte) bool {
	if typeName == nil {
		return true
	}
	refs := f.TypeNameRefs[names.Off : names.Off+names.Len]
	for i := range refs {
		if bytes.Equal(typeName, f.Slice(refs[i])) {
			return false
		}
	}
	return true
}

func (r *Resolvable) authorizeFrozenField(value *astjson.Value, field *FrozenField, valNode *FrozenNode) bool {
	if field.InfoIdx == 0 {
		return false
	}
	info := r.frozen.FieldInfo(field.InfoIdx)
	if info == nil || info.Flags&frozenFieldInfoHasAuthRule == 0 {
		return false
	}
	if r.ctx.authorizer == nil && !r.authorization.preFetchEnabled() {
		return false
	}
	if info.Flags&frozenFieldInfoHasSourceID == 0 {
		return false
	}
	f := r.frozen
	dataSourceID := f.Str(info.DataSourceID)
	dataSourceName := f.Str(info.DataSourceName)
	gc := r.frozenFieldAuthorizationCoordinate(value, info)
	result, authErr := r.authorization.decide(value, dataSourceID, gc)
	if authErr != nil {
		r.authorizationError = authErr
		return true
	}
	if result != nil {
		r.addRejectFrozenFieldError(result.Reason, DataSourceInfo{
			ID:   dataSourceID,
			Name: dataSourceName,
		}, valNode)
		return true
	}
	return false
}

func (r *Resolvable) frozenFieldAuthorizationCoordinate(value *astjson.Value, info *FrozenFieldInfo) GraphCoordinate {
	f := r.frozen
	typeName := f.Str(info.ExactParentTypeName)
	if !r.authorization.preFetchEnabled() && value != nil {
		if tn := value.GetStringBytes("__typename"); tn != nil {
			typeName = string(tn)
		}
	}
	return GraphCoordinate{
		TypeName:  typeName,
		FieldName: f.Str(info.Name),
	}
}

func (r *Resolvable) addRejectFrozenFieldError(reason string, ds DataSourceInfo, valNode *FrozenNode) {
	var path ListRef
	if valNode != nil {
		path = valNode.Path
	}
	r.pushFrozenPath(path)
	fieldPath := r.renderFieldPath()

	var errorMessage string
	if reason == "" {
		errorMessage = fmt.Sprintf("Unauthorized to load field '%s'.", fieldPath)
	} else {
		errorMessage = fmt.Sprintf("Unauthorized to load field '%s', Reason: %s.", fieldPath, reason)
	}
	r.ctx.appendSubgraphErrors(ds, errors.New(errorMessage),
		NewSubgraphError(ds, fieldPath, reason, 0))
	r.ensureErrorsInitialized()
	fastjsonext.AppendErrorWithExtensionsCodeToArray(r.astjsonArena, r.errors, errorMessage, errorcodes.UnauthorizedFieldOrType, r.path)
	r.popFrozenPath(path)
}

func (r *Resolvable) walkFrozenUnreachedFields(obj *FrozenNode) {
	f := r.frozen
	fields := f.Fields[obj.A : obj.A+obj.B]
	wasInside := r.inUnreachedSubtree
	r.inUnreachedSubtree = true
	for i := range fields {
		field := &fields[i]
		if !r.frozenFieldConditionHolds(field) {
			continue
		}
		valNode := f.Node(field.Value)
		if r.emitUnreachedFrozenFieldDeny(field, valNode) {
			continue
		}
		if valNode != nil {
			switch NodeKind(valNode.Kind) {
			case NodeKindObject, NodeKindArray:
				r.walkFrozenNode(field.Value, astjson.NullValue)
			}
		}
	}
	r.inUnreachedSubtree = wasInside
}

// frozenFieldConditionHolds ignores type conditions, because a missing object has no runtime type.
func (r *Resolvable) frozenFieldConditionHolds(field *FrozenField) bool {
	if field.ConditionIdx == 0 {
		return true
	}
	mask := r.activeConditionMask()
	guards := r.frozenSelectionGuards(field)
	for i := range guards {
		if mask.IsTrue(guards[i].ConditionID) {
			return true
		}
	}
	return len(guards) == 0 && mask.IsTrue(r.frozen.FieldConditions[field.ConditionIdx-1].ConditionID)
}

func (r *Resolvable) walkFrozenUnreachedItem(itemRef NodeRef) {
	itemNode := r.frozen.Node(itemRef)
	if itemNode == nil {
		return
	}
	switch NodeKind(itemNode.Kind) {
	case NodeKindObject, NodeKindArray:
	default:
		return
	}

	wasInside := r.inUnreachedSubtree
	r.inUnreachedSubtree = true

	r.pushNodePathElement([]string{"@"})
	r.walkFrozenNode(itemRef, astjson.NullValue)
	r.popNodePathElement([]string{"@"})

	r.inUnreachedSubtree = wasInside
}

func (r *Resolvable) emitUnreachedFrozenFieldDeny(field *FrozenField, valNode *FrozenNode) bool {
	if field.InfoIdx == 0 {
		return false
	}
	info := r.frozen.FieldInfo(field.InfoIdx)
	if info == nil || info.Flags&frozenFieldInfoHasAuthRule == 0 || info.Flags&frozenFieldInfoHasSourceID == 0 {
		return false
	}
	f := r.frozen
	dataSourceID := f.Str(info.DataSourceID)
	reason, denied := r.authorization.denyReason(dataSourceID, r.frozenFieldAuthorizationCoordinate(nil, info))
	if !denied {
		return false
	}
	r.addRejectFrozenFieldError(reason, DataSourceInfo{
		ID:   dataSourceID,
		Name: f.Str(info.DataSourceName),
	}, valNode)
	return true
}

func (r *Resolvable) walkFrozenArray(arr *FrozenNode, value *astjson.Value) bool {
	parent := value
	value = r.getByFrozenPath(value, arr.Path)
	itemRef := NodeRef(arr.A)
	if astjson.ValueIsNull(value) {
		if r.unreachedAuthWalk {
			r.pushFrozenPath(arr.Path)
			r.walkFrozenUnreachedItem(itemRef)
			r.popFrozenPath(arr.Path)
			if r.inUnreachedSubtree {
				return false
			}
		}
		if arr.Flags&frozenFlagNullable != 0 {
			return r.walkNull()
		}
		r.addNonNullableFieldError(r.frozenPathSlice(arr.Path), parent)
		return r.err()
	}

	r.pushFrozenPath(arr.Path)
	defer r.popFrozenPath(arr.Path)

	if value.Type() != astjson.TypeArray {
		r.addError("Array cannot represent non-array value.", r.frozenPathSlice(arr.Path))
		return r.err()
	}
	if r.render() {
		r.printBytes(lBrack)
	}
	values := value.GetArray()

	if len(values) == 0 && r.unreachedAuthWalk && !r.inUnreachedSubtree {
		r.walkFrozenUnreachedItem(itemRef)
	}

	f := r.frozen
	itemNode := f.Node(itemRef)

	if r.render() && r.options.EnableCostControl {
		fieldPath := r.renderFieldPath()
		stats := r.typeNameStats[fieldPath]
		var fallbackTypeName string
		if itemNode != nil && NodeKind(itemNode.Kind) == NodeKindObject {
			if meta := f.ObjectMeta(itemNode.Ext); meta != nil {
				fallbackTypeName = f.Str(meta.TypeName)
			}
		}
		for _, arrayValue := range values {
			if arrayValue.Type() == astjson.TypeNull {
				continue
			}
			stats.Size++
			var typeName string
			if b := arrayValue.GetStringBytes("__typename"); b != nil {
				typeName = string(b)
			} else if fallbackTypeName != "" {
				typeName = fallbackTypeName
			}
			if typeName != "" {
				if stats.TypeNames == nil {
					stats.TypeNames = make(map[string]int)
				}
				stats.TypeNames[typeName]++
			}
		}
		r.typeNameStats[fieldPath] = stats
	}

	hasPrintedValue := false
	for i, arrayValue := range values {
		skip := false
		if r.render() {
			if arr.Flags&frozenFlagSkipDeprecated != 0 {
				shouldIncludeDeprecated := false
				if arr.B != 0 {
					varName := f.Str(f.PathSegs[arr.B-1])
					if varName != "" {
						shouldIncludeDeprecated = r.ctx.Variables.GetBool(varName)
					}
				}
				isDeprecated := arrayValue.GetBool("isDeprecated")
				skip = isDeprecated && !shouldIncludeDeprecated
			} else if arr.Flags&frozenFlagHasCustomSkip != 0 && arr.B != 0 {
				skip = f.SkipItems[arr.B-1](r.ctx, arrayValue)
			}
		}
		if skip {
			continue
		}

		if r.render() && i != 0 && hasPrintedValue {
			r.printBytes(comma)
		}

		hasPrintedValue = true

		r.pushArrayPathElement(i)
		err := r.walkFrozenNode(itemRef, arrayValue)
		r.popArrayPathElement()
		if err {
			if itemNode != nil && (NodeKind(itemNode.Kind) == NodeKindObject || NodeKind(itemNode.Kind) == NodeKindArray) && itemNode.Flags&frozenFlagNullable != 0 {
				value.SetArrayItem(r.astjsonArena, i, astjson.NullValue)
				continue
			}
			if arr.Flags&frozenFlagNullable != 0 {
				if arr.Path.Len == 0 {
					return true
				}
				r.setNullByFrozenPath(parent, arr.Path)
				return false
			}
			return err
		}
	}
	if r.render() {
		r.printBytes(rBrack)
	}
	return false
}

func (r *Resolvable) recordFrozenObjectTypeStats(obj *FrozenNode, objTypeName string, typeName []byte) {
	if obj.Path.Len == 0 {
		return
	}
	fieldPath := r.renderFieldPath()
	stats := r.typeNameStats[fieldPath]
	stats.Size++
	if stats.TypeNames == nil {
		stats.TypeNames = make(map[string]int, 1)
	}
	name := objTypeName
	if typeName != nil {
		name = string(typeName)
	}
	stats.TypeNames[name]++
	r.typeNameStats[fieldPath] = stats
}

func (r *Resolvable) recordFrozenFieldReached(value *astjson.Value, fieldGlobalIdx uint32, field *FrozenField, valNode *FrozenNode) {
	if r.reachedFrozenFields == nil {
		r.reachedFrozenFields = make(map[uint32]struct{})
	}
	if _, ok := r.reachedFrozenFields[fieldGlobalIdx]; ok {
		return
	}
	if r.frozenFieldHasDenyDecision(value, field) {
		return
	}
	r.reachedFrozenFields[fieldGlobalIdx] = struct{}{}
	var nodePath ListRef
	if valNode != nil {
		nodePath = valNode.Path
	}
	r.pushFrozenPath(nodePath)
	fieldPath := r.renderFieldPath()
	r.popFrozenPath(nodePath)
	if _, ok := r.typeNameStats[fieldPath]; !ok {
		r.typeNameStats[fieldPath] = TypeNameStats{}
	}
}

func (r *Resolvable) frozenFieldHasDenyDecision(value *astjson.Value, field *FrozenField) bool {
	if field.InfoIdx == 0 {
		return false
	}
	info := r.frozen.FieldInfo(field.InfoIdx)
	if info == nil || info.Flags&frozenFieldInfoHasAuthRule == 0 || info.Flags&frozenFieldInfoHasSourceID == 0 {
		return false
	}
	_, denied := r.authorization.denyReason(r.frozen.Str(info.DataSourceID), r.frozenFieldAuthorizationCoordinate(value, info))
	return denied
}

func (r *Resolvable) walkFrozenStaticString(n *FrozenNode) bool {
	if r.render() {
		r.printBytes(quote)
		r.printBytes(r.frozen.Slice(StrRef{Off: n.A, Len: n.B}))
		r.printBytes(quote)
	}
	return false
}

func (r *Resolvable) walkFrozenString(s *FrozenNode, value *astjson.Value) bool {
	parent := value
	value = r.getByFrozenPath(value, s.Path)
	nullable := s.Flags&frozenFlagNullable != 0
	if astjson.ValueIsNull(value) {
		if nullable {
			return r.walkNull()
		}
		r.addNonNullableFieldError(r.frozenPathSlice(s.Path), parent)
		return r.err()
	}
	if value.Type() != astjson.TypeString {
		r.marshalBuf = value.MarshalTo(r.marshalBuf[:0])
		r.addError(fmt.Sprintf("String cannot represent non-string value: \"%s\"", string(r.marshalBuf)), r.frozenPathSlice(s.Path))
		return r.err()
	}
	if r.render() {
		if s.Flags&frozenFlagIsTypeName != 0 {
			content := value.GetStringBytes()
			for i := range r.renameTypeNames {
				if bytes.Equal(content, r.renameTypeNames[i].From) {
					r.printBytes(quote)
					r.printBytes(r.renameTypeNames[i].To)
					r.printBytes(quote)
					return false
				}
			}
			r.printNode(value)
			return false
		}
		if s.Flags&frozenFlagUnescapeResponseJSON != 0 {
			content := value.GetStringBytes()
			content = bytes.ReplaceAll(content, []byte(`\"`), []byte(`"`))
			if !gjson.ValidBytes(content) {
				r.printBytes(quote)
				r.printBytes(content)
				r.printBytes(quote)
			} else {
				r.renderScalarFieldBytes(content, nullable)
			}
		} else if buf, ok := r.out.(*bytes.Buffer); ok && r.printErr == nil &&
			r.ctx != nil && r.ctx.fieldRenderer == nil && buf.Available() >= len(value.GetStringBytes())+2 {
			// Use spare output capacity instead of copying through marshalBuf.
			// MarshalTo can still grow the slice if escaping needs more space.
			_, r.printErr = buf.Write(value.MarshalTo(buf.AvailableBuffer()))
		} else {
			r.renderScalarFieldValue(value, nullable)
		}
	}
	return false
}

func (r *Resolvable) walkFrozenBoolean(b *FrozenNode, value *astjson.Value) bool {
	parent := value
	value = r.getByFrozenPath(value, b.Path)
	nullable := b.Flags&frozenFlagNullable != 0
	if astjson.ValueIsNull(value) {
		if nullable {
			return r.walkNull()
		}
		r.addNonNullableFieldError(r.frozenPathSlice(b.Path), parent)
		return r.err()
	}
	if value.Type() != astjson.TypeTrue && value.Type() != astjson.TypeFalse {
		r.marshalBuf = value.MarshalTo(r.marshalBuf[:0])
		r.addError(fmt.Sprintf("Bool cannot represent non-boolean value: \"%s\"", string(r.marshalBuf)), r.frozenPathSlice(b.Path))
		return r.err()
	}
	if r.render() {
		r.renderScalarFieldValue(value, nullable)
	}
	return false
}

func (r *Resolvable) walkFrozenInteger(i *FrozenNode, value *astjson.Value) bool {
	parent := value
	value = r.getByFrozenPath(value, i.Path)
	nullable := i.Flags&frozenFlagNullable != 0
	if astjson.ValueIsNull(value) {
		if nullable {
			return r.walkNull()
		}
		r.addNonNullableFieldError(r.frozenPathSlice(i.Path), parent)
		return r.err()
	}
	if value.Type() != astjson.TypeNumber {
		r.marshalBuf = value.MarshalTo(r.marshalBuf[:0])
		r.addError(fmt.Sprintf("Int cannot represent non-integer value: \"%s\"", string(r.marshalBuf)), r.frozenPathSlice(i.Path))
		return r.err()
	}
	if r.render() {
		r.renderScalarFieldValue(value, nullable)
	}
	return false
}

func (r *Resolvable) walkFrozenFloat(f *FrozenNode, value *astjson.Value) bool {
	parent := value
	value = r.getByFrozenPath(value, f.Path)
	nullable := f.Flags&frozenFlagNullable != 0
	if astjson.ValueIsNull(value) {
		if nullable {
			return r.walkNull()
		}
		r.addNonNullableFieldError(r.frozenPathSlice(f.Path), parent)
		return r.err()
	}
	if !r.render() {
		if value.Type() != astjson.TypeNumber {
			r.marshalBuf = value.MarshalTo(r.marshalBuf[:0])
			r.addError(fmt.Sprintf("Float cannot represent non-float value: \"%s\"", string(r.marshalBuf)), r.frozenPathSlice(f.Path))
			return r.err()
		}
	}
	if r.render() {
		if r.options.ApolloCompatibilityTruncateFloatValues {
			floatValue := value.GetFloat64()
			if floatValue == float64(int64(floatValue)) {
				_, _ = fmt.Fprintf(r.out, "%d", int64(floatValue))
				return false
			}
		}
		r.renderScalarFieldValue(value, nullable)
	}
	return false
}

func (r *Resolvable) walkFrozenBigInt(b *FrozenNode, value *astjson.Value) bool {
	parent := value
	value = r.getByFrozenPath(value, b.Path)
	nullable := b.Flags&frozenFlagNullable != 0
	if astjson.ValueIsNull(value) {
		if nullable {
			return r.walkNull()
		}
		r.addNonNullableFieldError(r.frozenPathSlice(b.Path), parent)
		return r.err()
	}
	if r.render() {
		r.renderScalarFieldValue(value, nullable)
	}
	return false
}

func (r *Resolvable) walkFrozenScalar(s *FrozenNode, value *astjson.Value) bool {
	parent := value
	value = r.getByFrozenPath(value, s.Path)
	nullable := s.Flags&frozenFlagNullable != 0
	if astjson.ValueIsNull(value) {
		if nullable {
			return r.walkNull()
		}
		r.addNonNullableFieldError(r.frozenPathSlice(s.Path), parent)
		return r.err()
	}
	if r.render() {
		r.renderScalarFieldValue(value, nullable)
	}
	return false
}

func (r *Resolvable) walkFrozenCustom(c *FrozenNode, value *astjson.Value) bool {
	parent := value
	value = r.getByFrozenPath(value, c.Path)
	nullable := c.Flags&frozenFlagNullable != 0
	if astjson.ValueIsNull(value) {
		if nullable {
			return r.walkNull()
		}
		r.addNonNullableFieldError(r.frozenPathSlice(c.Path), parent)
		return r.err()
	}
	r.marshalBuf = value.MarshalTo(r.marshalBuf[:0])
	resolved, err := r.frozen.CustomResolvers[c.A-1].Resolve(r.ctx, r.marshalBuf)
	if err != nil {
		r.addError(err.Error(), r.frozenPathSlice(c.Path))
		return r.err()
	}
	if r.render() {
		r.renderScalarFieldBytes(resolved, nullable)
	}
	return false
}

func (r *Resolvable) renderFrozenInaccessibleEnumValueError(e *FrozenNode, typeName string) {
	buf := pool.BytesBuffer.Get()
	defer pool.BytesBuffer.Put(buf)
	_, _ = buf.WriteString("Invalid value found for ")
	pathLength := len(r.path)
	if pathLength > 1 && r.path[pathLength-1].Name == "" {
		r.writeArrayElementToBuffer(buf, typeName)
		if r.options.ApolloCompatibilityValueCompletionInExtensions {
			r.addValueCompletion(buf.String(), errorcodes.InvalidGraphql)
		} else {
			r.addErrorWithCode(buf.String(), errorcodes.InvalidGraphql)
		}
		return
	}
	_, _ = buf.WriteString("field ")
	if e.Path.Len == 0 {
		if pathLength < 1 {
			_, _ = buf.WriteString(invalidPath)
		} else {
			_, _ = buf.WriteString(r.renderRootFieldCoordinates(r.path[pathLength-1].Name))
		}
		_, _ = buf.WriteString(".")
		return
	}
	lastSeg := r.frozen.Str(r.frozen.PathSegs[e.Path.Off+e.Path.Len-1])
	switch pathLength {
	case 0:
		_, _ = buf.WriteString(r.renderRootFieldCoordinates(lastSeg))
		_, _ = buf.WriteString(".")
	default:
		_, _ = buf.WriteString(r.enclosingTypeName())
		_, _ = buf.WriteString(".")
		_, _ = buf.WriteString(lastSeg)
		_, _ = buf.WriteString(".")
	}
	if r.options.ApolloCompatibilityValueCompletionInExtensions {
		r.addValueCompletionWithPath(buf.String(), errorcodes.InvalidGraphql, r.frozenPathSlice(e.Path))
	} else {
		r.addErrorWithCodeAndPath(buf.String(), errorcodes.InvalidGraphql, r.frozenPathSlice(e.Path))
	}
}

func (r *Resolvable) walkFrozenEnum(e *FrozenNode, value *astjson.Value) bool {
	parent := value
	value = r.getByFrozenPath(value, e.Path)
	nullable := e.Flags&frozenFlagNullable != 0
	if astjson.ValueIsNull(value) {
		if nullable {
			return r.walkNull()
		}
		r.addNonNullableFieldError(r.frozenPathSlice(e.Path), parent)
		return r.err()
	}
	f := r.frozen
	typeName := f.Str(StrRef{Off: e.A, Len: e.B})
	if value.Type() != astjson.TypeString {
		r.marshalBuf = value.MarshalTo(r.marshalBuf[:0])
		r.addErrorWithCodeAndPath(fmt.Sprintf(`Enum "%s" cannot represent value: %s`, typeName, string(r.marshalBuf)), errorcodes.InternalServerError, r.frozenPathSlice(e.Path))
		return r.err()
	}
	meta := f.EnumMeta(e.Ext)
	valueString := unsafebytes.BytesToString(value.GetStringBytes())
	if !f.isValidEnumValue(meta, valueString) {
		if !r.render() {
			if r.options.ApolloCompatibilityValueCompletionInExtensions {
				r.renderFrozenInaccessibleEnumValueError(e, typeName)
			} else {
				r.addErrorWithCodeAndPath(fmt.Sprintf(`Enum "%s" cannot represent value: "%s"`, typeName, string(value.GetStringBytes())), errorcodes.InternalServerError, r.frozenPathSlice(e.Path))
			}
		}
		if nullable {
			return r.walkNull()
		}
		return r.err()
	}
	if !f.isAccessibleEnumValue(meta, valueString) {
		if !r.render() {
			r.renderFrozenInaccessibleEnumValueError(e, typeName)
		}
		if nullable {
			return r.walkNull()
		}
		return r.err()
	}
	if r.render() {
		r.renderEnumValue(value, nullable)
	}
	return false
}

// Unused import guard for strconv if needed later
var _ = strconv.Itoa
