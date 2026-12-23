// Contracts: variants of a graph that hide what has certain tags, or what lacks them.
// Types are marked one by one, since what a type hides doesn't depend on others.
// `specs` says what may stay visible and what may be hidden, and the proofs that this is so.
package contracts

// What a contract has to know about a type, field, enum value, input field or argument.
type Part struct {
	// Clients don't see it.
	IsHidden bool
	// It has tags, of whatever name.
	HasTags bool
	// It has a tag that the contract includes.
	IsIncluded bool
	// It has a tag that the contract excludes.
	IsExcluded bool
}

// A field, enum value or input field.
type Child struct {
	Part Part
	// Only fields have them.
	Arguments []Part
}

// A type of the graph.
type Item struct {
	Part     Part
	Children []Child
}

// Whether one of them has a tag.
func areTagged(parts []Part) bool {
	for _, part := range parts {
		if part.HasTags {
			return true
		}
	}
	return false
}

// Whether a child or an argument of it has a tag.
//
// Rattle proves:
//
//	ensures { result ≡ false → specs.Each specs.IsChildNotIncluded children.now }
func hasTagged(children []Child) bool {
	for _, child := range children {
		if child.Part.HasTags || child.Part.IsIncluded || areTagged(child.Arguments) {
			return true
		}
	}
	return false
}

// Hides a child that isn't included. Returns whether it is left.
//
// Rattle proves:
//
//	ensures marks { specs.IsIncluded child.old child.new }
//	ensures rest { result ≡ false → child.new.part.is_hidden ≡ true }
func includeChild(child *Child) bool {
	child.Part.IsHidden = child.Part.IsHidden || !child.Part.IsIncluded
	return !child.Part.IsHidden
}

// Returns whether any child is left.
//
// Rattle proves:
//
//	ensures marks { specs.AreMarked specs.IsIncluded children.old children.new }
//	ensures rest { result ≡ false → specs.AreHidden children.new }
func include(children *[]Child) bool {
	isAnyLeft := false
	position := 0
	for position < len(*children) {
		isLeft := includeChild(&(*children)[position])
		isAnyLeft = isAnyLeft || isLeft
		position += 1
	}
	return isAnyLeft
}

// Rattle proves:
//
//	ensures { specs.IsExcluded argument.old argument.new }
func excludeArgument(argument *Part) {
	argument.IsHidden = argument.IsHidden || argument.IsExcluded
}

// Rattle proves:
//
//	ensures { specs.AreMarked specs.IsExcluded arguments.old arguments.new }
func excludeArguments(arguments *[]Part) {
	position := 0
	for position < len(*arguments) {
		excludeArgument(&(*arguments)[position])
		position += 1
	}
}

// Hides a child or arguments of it that are excluded.
// Returns whether it is left. A child without tags counts even if it was hidden before.
//
// Rattle proves:
//
//	ensures marks { specs.IsChildExcluded child.old child.new }
//	ensures rest { result ≡ false → child.new.part.is_hidden ≡ true }
func excludeChild(child *Child) bool {
	isTagged := child.Part.HasTags || areTagged(child.Arguments)
	child.Part.IsHidden = child.Part.IsHidden || child.Part.IsExcluded
	if child.Part.IsHidden {
		return !isTagged
	}
	excludeArguments(&child.Arguments)
	return true
}

// Returns whether any child is left.
//
// Rattle proves:
//
//	ensures marks { specs.AreMarked specs.IsChildExcluded children.old children.new }
//	ensures rest { result ≡ false → specs.AreHidden children.new }
func exclude(children *[]Child) bool {
	isAnyLeft := false
	position := 0
	for position < len(*children) {
		isLeft := excludeChild(&(*children)[position])
		isAnyLeft = isAnyLeft || isLeft
		position += 1
	}
	return isAnyLeft
}

// Marks what a contract hides. Includes come first, then excludes, and either can be missing.
//
// Rattle proves:
//
//	ensures { specs.IsMarked includes excludes item.old item.new }
func Mark(item *Item, includes bool, excludes bool) {
	if item.Part.IsHidden {
		return
	}
	if includes && !item.Part.IsIncluded {
		if !hasTagged(item.Children) || !include(&item.Children) {
			item.Part.IsHidden = true
			return
		}
	}
	if !excludes {
		return
	}
	if item.Part.IsExcluded || (!exclude(&item.Children) && !(len(item.Children) == 0)) {
		item.Part.IsHidden = true
	}
}
