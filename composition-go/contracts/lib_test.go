package contracts

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// The reference predicates of `specs` in engine/contracts/specs/Lib.antt.

// hidden_if is_unwanted part = record part { is_hidden = part.is_hidden || is_unwanted }
func hiddenIf(isUnwanted bool, part Part) Part {
	part.IsHidden = part.IsHidden || isUnwanted
	return part
}

func cloneChild(child Child) Child {
	return Child{Part: child.Part, Arguments: slices.Clone(child.Arguments)}
}

func cloneChildren(children []Child) []Child {
	var cloned []Child
	if children != nil {
		cloned = make([]Child, len(children))
	}
	for i, child := range children {
		cloned[i] = cloneChild(child)
	}
	return cloned
}

func cloneItem(item Item) Item {
	return Item{Part: item.Part, Children: cloneChildren(item.Children)}
}

func equalChild(first, second Child) bool {
	return first.Part == second.Part && slices.Equal(first.Arguments, second.Arguments)
}

// AreMarked IsMarkedAs before after: the same length, and the relation at each position.
func areMarked[A any](isMarkedAs func(before, after A) bool, before, after []A) bool {
	if len(after) != len(before) {
		return false
	}
	for position := range before {
		if !isMarkedAs(before[position], after[position]) {
			return false
		}
	}
	return true
}

// IsIncluded before after = after ≡ record before { part = hidden_if (not before.part.is_included) before.part }
func isIncluded(before, after Child) bool {
	want := cloneChild(before)
	want.Part = hiddenIf(!before.Part.IsIncluded, before.Part)
	return equalChild(after, want)
}

// IsExcluded before after = after ≡ hidden_if before.is_excluded before
func isExcluded(before, after Part) bool {
	return after == hiddenIf(before.IsExcluded, before)
}

// IsChildExcluded before after = (after.part ≡ hidden_if before.part.is_excluded before.part)
//
//	× (after.part.is_hidden ≡ false → AreMarked IsExcluded before.arguments after.arguments)
func isChildExcluded(before, after Child) bool {
	return after.Part == hiddenIf(before.Part.IsExcluded, before.Part) &&
		(after.Part.IsHidden || areMarked(isExcluded, before.Arguments, after.Arguments))
}

// Each Holds list
func each[A any](holds func(A) bool, list []A) bool {
	for _, x := range list {
		if !holds(x) {
			return false
		}
	}
	return true
}

// AreHidden = Each λ child. child.part.is_hidden ≡ true
func areHidden(children []Child) bool {
	return each(func(child Child) bool { return child.Part.IsHidden }, children)
}

// IsChildNotIncluded child = child.part.is_included ≡ false
func isChildNotIncluded(child Child) bool {
	return !child.Part.IsIncluded
}

// IsVisible part = part.is_hidden ≡ false
func isVisible(part Part) bool {
	return !part.IsHidden
}

// IsNothingExcluded
func isNothingExcluded(item Item) bool {
	return !isVisible(item.Part) || (!item.Part.IsExcluded && each(func(child Child) bool {
		return !isVisible(child.Part) || (!child.Part.IsExcluded && each(func(argument Part) bool {
			return !isVisible(argument) || !argument.IsExcluded
		}, child.Arguments))
	}, item.Children))
}

// IsOnlyIncluded
func isOnlyIncluded(item Item) bool {
	return !isVisible(item.Part) || item.Part.IsIncluded ||
		each(func(child Child) bool { return !isVisible(child.Part) || child.Part.IsIncluded }, item.Children)
}

// IsUnwanted includes excludes item child
func isUnwanted(includes, excludes bool, item Item, child Child) bool {
	return child.Part.IsHidden ||
		(excludes && child.Part.IsExcluded) ||
		(includes && !item.Part.IsIncluded && !child.Part.IsIncluded)
}

// KeepsPart before after = after ≡ hidden_if after.is_hidden before
func keepsPart(before, after Part) bool {
	return after == hiddenIf(after.IsHidden, before)
}

// The fields of the record IsMarked includes excludes before after.

func isMarkedNothingExcluded(includes, excludes bool, before, after Item) bool {
	return !excludes || isNothingExcluded(after)
}

func isMarkedOnlyIncluded(includes, excludes bool, before, after Item) bool {
	return !includes || isOnlyIncluded(after)
}

func isMarkedKeeps(includes, excludes bool, before, after Item) bool {
	return keepsPart(before.Part, after.Part) &&
		areMarked(func(b, a Child) bool { return keepsPart(b.Part, a.Part) }, before.Children, after.Children)
}

func isMarkedChildren(includes, excludes bool, before, after Item) bool {
	for position := range before.Children {
		if position < len(after.Children) && after.Children[position].Part.IsHidden &&
			!isUnwanted(includes, excludes, before, before.Children[position]) {
			return false
		}
	}
	return true
}

func isMarkedArguments(includes, excludes bool, before, after Item) bool {
	for position := range before.Children {
		if position >= len(after.Children) || !isVisible(after.Children[position].Part) {
			continue
		}
		if !areMarked(func(b, a Part) bool { return a == b || (excludes && isExcluded(b, a)) },
			before.Children[position].Arguments, after.Children[position].Arguments) {
			return false
		}
	}
	return true
}

func isMarkedItem(includes, excludes bool, before, after Item) bool {
	return !after.Part.IsHidden ||
		before.Part.IsHidden ||
		(excludes && before.Part.IsExcluded) ||
		each(func(child Child) bool { return isUnwanted(includes, excludes, before, child) }, before.Children)
}

// The exhaustive domain: all 16 parts; children with no or one argument; items with no or one child.
// The random domain: items with up to 4 children of up to 3 arguments, with parts that are often all false.
const randomCases = 100000

func allParts() []Part {
	var parts []Part
	for bits := range 16 {
		parts = append(parts, Part{IsHidden: bits&1 != 0, HasTags: bits&2 != 0, IsIncluded: bits&4 != 0, IsExcluded: bits&8 != 0})
	}
	return parts
}

func smallChildren() []Child {
	var children []Child
	for _, part := range allParts() {
		children = append(children, Child{Part: part})
		for _, argument := range allParts() {
			children = append(children, Child{Part: part, Arguments: []Part{argument}})
		}
	}
	return children
}

func smallItems() []Item {
	var items []Item
	for _, part := range allParts() {
		items = append(items, Item{Part: part})
		for _, child := range smallChildren() {
			items = append(items, Item{Part: part, Children: []Child{child}})
		}
	}
	return items
}

func randomPart(r *rand.Rand) Part {
	bit := func() bool { return r.IntN(3) == 0 }
	return Part{IsHidden: bit(), HasTags: bit(), IsIncluded: bit(), IsExcluded: bit()}
}

func randomChild(r *rand.Rand) Child {
	child := Child{Part: randomPart(r)}
	for range r.IntN(4) {
		child.Arguments = append(child.Arguments, randomPart(r))
	}
	return child
}

func randomItem(r *rand.Rand) Item {
	item := Item{Part: randomPart(r)}
	for range r.IntN(5) {
		item.Children = append(item.Children, randomChild(r))
	}
	return item
}

func childCases(f func(child Child)) {
	for _, child := range smallChildren() {
		f(child)
	}
	r := rand.New(rand.NewPCG(30, 30))
	for range randomCases {
		f(randomChild(r))
	}
}

func itemCases(f func(item Item)) {
	for _, item := range smallItems() {
		f(item)
	}
	r := rand.New(rand.NewPCG(31, 31))
	for range randomCases {
		f(randomItem(r))
	}
}

func TestHasTaggedReturnsFalseOnlyIfNoChildIsIncluded(t *testing.T) {
	itemCases(func(item Item) {
		if !hasTagged(item.Children) && !each(isChildNotIncluded, item.Children) {
			t.Fatalf("hasTagged(%+v) is false", item.Children)
		}
	})
}

func TestIncludeChildHidesTheChildIfItIsNotIncludedAndChangesNothingElse(t *testing.T) {
	childCases(func(old Child) {
		child := cloneChild(old)
		includeChild(&child)
		if !isIncluded(old, child) {
			t.Fatalf("includeChild(%+v) gave %+v", old, child)
		}
	})
}

func TestIncludeChildReturnsFalseOnlyIfTheChildIsHidden(t *testing.T) {
	childCases(func(old Child) {
		child := cloneChild(old)
		if !includeChild(&child) && !child.Part.IsHidden {
			t.Fatalf("includeChild(%+v) is false for a visible child", old)
		}
	})
}

func TestIncludeHidesEachChildThatIsNotIncludedAndKeepsTheNumberOfChildren(t *testing.T) {
	itemCases(func(item Item) {
		children := cloneChildren(item.Children)
		include(&children)
		if !areMarked(isIncluded, item.Children, children) {
			t.Fatalf("include(%+v) gave %+v", item.Children, children)
		}
	})
}

func TestIncludeReturnsFalseOnlyIfEveryChildIsHidden(t *testing.T) {
	itemCases(func(item Item) {
		children := cloneChildren(item.Children)
		if !include(&children) && !areHidden(children) {
			t.Fatalf("include(%+v) is false, but %+v has a visible child", item.Children, children)
		}
	})
}

func TestExcludeArgumentHidesTheArgumentIfItIsExcludedAndChangesNothingElse(t *testing.T) {
	for _, old := range allParts() {
		argument := old
		excludeArgument(&argument)
		if !isExcluded(old, argument) {
			t.Fatalf("excludeArgument(%+v) gave %+v", old, argument)
		}
	}
}

func TestExcludeArgumentsHidesEachArgumentThatIsExcludedAndKeepsTheNumberOfArguments(t *testing.T) {
	childCases(func(child Child) {
		arguments := slices.Clone(child.Arguments)
		excludeArguments(&arguments)
		if !areMarked(isExcluded, child.Arguments, arguments) {
			t.Fatalf("excludeArguments(%+v) gave %+v", child.Arguments, arguments)
		}
	})
}

func TestExcludeChildHidesTheChildIfItIsExcludedAndTheArgumentsOfAVisibleChildThatAreExcluded(t *testing.T) {
	childCases(func(old Child) {
		child := cloneChild(old)
		excludeChild(&child)
		if !isChildExcluded(old, child) {
			t.Fatalf("excludeChild(%+v) gave %+v", old, child)
		}
	})
}

func TestExcludeChildReturnsFalseOnlyIfTheChildIsHidden(t *testing.T) {
	childCases(func(old Child) {
		child := cloneChild(old)
		if !excludeChild(&child) && !child.Part.IsHidden {
			t.Fatalf("excludeChild(%+v) is false for a visible child", old)
		}
	})
}

func TestExcludeMarksEachChildAsExcludeChildDoesAndKeepsTheNumberOfChildren(t *testing.T) {
	itemCases(func(item Item) {
		children := cloneChildren(item.Children)
		exclude(&children)
		if !areMarked(isChildExcluded, item.Children, children) {
			t.Fatalf("exclude(%+v) gave %+v", item.Children, children)
		}
	})
}

func TestExcludeReturnsFalseOnlyIfEveryChildIsHidden(t *testing.T) {
	itemCases(func(item Item) {
		children := cloneChildren(item.Children)
		if !exclude(&children) && !areHidden(children) {
			t.Fatalf("exclude(%+v) is false, but %+v has a visible child", item.Children, children)
		}
	})
}

// Each field of `specs.IsMarked includes excludes item.old item.new`, for both values of `includes` and `excludes`.
func checkMark(t *testing.T, field string, holds func(includes, excludes bool, before, after Item) bool) {
	t.Helper()
	itemCases(func(before Item) {
		for _, includes := range []bool{false, true} {
			for _, excludes := range []bool{false, true} {
				after := cloneItem(before)
				Mark(&after, includes, excludes)
				if !holds(includes, excludes, before, after) {
					t.Fatalf("IsMarked.%s fails for Mark(%+v, %v, %v), which gave %+v", field, before, includes, excludes, after)
				}
			}
		}
	})
}

func TestMarkWithExcludesLeavesNoVisiblePartWithAnExcludedTag(t *testing.T) {
	checkMark(t, "nothing_excluded", isMarkedNothingExcluded)
}

func TestMarkWithIncludesLeavesOnlyIncludedChildrenVisibleInAVisibleTypeWithoutAnIncludedTag(t *testing.T) {
	checkMark(t, "only_included", isMarkedOnlyIncluded)
}

func TestMarkKeepsTheTagsOfTheTypeAndOfEachChildAndTheNumberOfChildrenAndHidesNothingThatWasHidden(t *testing.T) {
	checkMark(t, "keeps", isMarkedKeeps)
}

func TestMarkHidesAChildOnlyIfItWasHiddenOrIsExcludedOrIsNotIncludedInATypeWithoutAnIncludedTag(t *testing.T) {
	checkMark(t, "children", isMarkedChildren)
}

func TestMarkLeavesTheArgumentsOfAVisibleChildAsTheyWereOrWithExcludesHidesThoseThatAreExcluded(t *testing.T) {
	checkMark(t, "arguments", isMarkedArguments)
}

func TestMarkHidesTheTypeOnlyIfItWasHiddenOrIsExcludedOrEachOfItsChildrenIsUnwanted(t *testing.T) {
	checkMark(t, "item", isMarkedItem)
}
