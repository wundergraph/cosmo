package messages

import (
	"slices"
	"strconv"
	"strings"
)

// Why a field can't be resolved.

// quotationJoin, `const QUOTATION_JOIN: &str = "\", \"";` in the Rattle file, is the one declared in composite.go:
// a Go package has one scope, so it cannot be declared twice.

// Longer paths lose their middle.
const maxPathEnds int = 5

type StepKind uint8

const (
	StepField StepKind = iota
	// The type condition of an inline fragment.
	StepFragment
)

type Step struct {
	Kind StepKind
	Name string
}

type UnresolvableField struct {
	TypeName  string
	Name      string
	Resolving []string
	// Subgraphs that define the field `@external` and were within reach.
	External []string
}

// The first entity above the field.
type Ancestor struct {
	TypeName string
	// The subgraphs that return it.
	Subgraphs []string
	// Per subgraph that can be entered, its keys, and which of `subgraphs` satisfy them.
	Targets []Pair[string, []Pair[string, []string]]
}

func (self *UnresolvableField) Coordinates() string {
	return self.TypeName + "." + self.Name
}

func (self *UnresolvableField) isIn(subgraph string) bool {
	return slices.Contains(self.Resolving, subgraph) || slices.Contains(self.External, subgraph)
}

// plural, the same function as in composite.rs, is the one declared in composite.go:
// a Go package has one scope, so it cannot be declared twice.

func SelectionSet(path []Step, field string, isLeaf bool) string {
	truncated := 0
	if len(path) > maxPathEnds*2 {
		truncated = len(path) - maxPathEnds*2
	}
	isTruncated := truncated > 1
	shown := slices.Clone(path)
	if isTruncated {
		shown = slices.Delete(shown, maxPathEnds+1, maxPathEnds+truncated)
	}
	output := ""
	for index, step := range shown {
		indent := strings.Repeat(" ", index+1)
		if isTruncated && index == maxPathEnds+1 {
			output += indent + "... # and " + strconv.Itoa(truncated) + " truncated selections\n"
		}
		var prefix, name string
		switch step.Kind {
		case StepField:
			prefix, name = "", step.Name
		case StepFragment:
			prefix, name = "... on ", step.Name
		}
		output += indent + prefix + name + " {\n"
	}
	depth := len(shown)
	output += strings.Repeat(" ", depth+1)
	output += field
	if isLeaf {
		output += " <--\n"
	} else {
		output += " { <--\n" + strings.Repeat(" ", depth+3) + "...\n" + strings.Repeat(" ", depth+2) + "}\n"
	}
	for index := depth - 1; index >= 0; index-- {
		output += strings.Repeat(" ", index+1)
		output += "}\n"
	}
	return output
}

func definitionReasons(rootCoordinates string, rootSubgraphs []string, field *UnresolvableField) []string {
	coordinates := field.Coordinates()
	reasons := []string{
		"The root type field \"" + rootCoordinates + "\" is defined in the following subgraph" +
			plural(len(rootSubgraphs)) + ": \"" + strings.Join(rootSubgraphs, quotationJoin) + "\".",
	}
	resolving := plural(len(field.Resolving)) + ": \"" + strings.Join(field.Resolving, quotationJoin) + "\"."
	if len(field.External) == 0 {
		reasons = append(reasons, "The field \""+coordinates+"\" is defined in the following subgraph"+resolving)
		return reasons
	}
	reasons = append(reasons,
		"The field \""+coordinates+"\" is defined (and resolvable) in the following subgraph"+resolving,
	)
	reasons = append(reasons,
		"The field \""+coordinates+"\" is defined \"@external\" (and unresolvable) in the following subgraph"+
			plural(len(field.External))+": \""+strings.Join(field.External, quotationJoin)+"\".",
	)
	return reasons
}

func noTargetEntities(typeName string) string {
	return "The type \"" + typeName +
		"\" has no accessible target entities (resolvable @key directives) in any other subgraph, so accessing other subgraphs is not possible."
}

func noOtherAncestors(field *UnresolvableField) string {
	return "The type \"" + field.TypeName +
		"\" is not a descendant of any other entity ancestors that can provide a shared route to access \"" + field.Name + "\"."
}

// `from` is the subgraph that can't reach the field.
func Reasons(
	rootCoordinates string,
	rootSubgraphs []string,
	field *UnresolvableField,
	ancestor *Ancestor,
	from string,
) []string {
	reasons := definitionReasons(rootCoordinates, rootSubgraphs, field)
	if ancestor == nil {
		if len(rootSubgraphs) > 1 {
			reasons = append(reasons,
				"None of the subgraphs that shares the same root type field \""+rootCoordinates+
					"\" can provide a route to access \""+field.Name+"\".",
			)
		}
		reasons = append(reasons,
			"The type \""+field.TypeName+
				"\" is not a descendant of an entity ancestor that can provide a shared route to access \""+field.Name+"\".",
		)
		reasons = append(reasons, noTargetEntities(field.TypeName))
		return reasons
	}
	hasTarget := false
	for _, entry := range ancestor.Targets {
		target, keys := entry.First, entry.Second
		if !field.isIn(target) {
			continue
		}
		hasTarget = true
		if target == from {
			continue
		}
		for _, keyEntry := range keys {
			key := keyEntry.First
			reasons = append(reasons,
				"The entity ancestor \""+ancestor.TypeName+"\" in subgraph \""+from+
					"\" does not satisfy the key field set \""+key+"\" to access subgraph \""+target+"\".",
			)
		}
	}
	if !hasTarget {
		reasons = append(reasons, noTargetsWithField(ancestor.TypeName, []string{from}, field.Coordinates()))
	}
	reasons = append(reasons, noOtherAncestors(field))
	if field.TypeName != ancestor.TypeName {
		reasons = append(reasons, noTargetEntities(field.TypeName))
	}
	return reasons
}

func noTargetsWithField(typeName string, subgraphs []string, coordinates string) string {
	return "The entity ancestor \"" + typeName + "\" in subgraph" + plural(len(subgraphs)) + " \"" +
		strings.Join(subgraphs, quotationJoin) +
		"\" has no accessible target entities (resolvable @key directives) in the subgraphs where \"" + coordinates +
		"\" is defined."
}

// The reasons below a root field that several subgraphs share.
func SharedReasons(
	rootCoordinates string,
	rootSubgraphs []string,
	field *UnresolvableField,
	ancestor *Ancestor,
) []string {
	reasons := definitionReasons(rootCoordinates, rootSubgraphs, field)
	coordinates := field.Coordinates()
	isEntity := field.TypeName == ancestor.TypeName
	hasTarget := false
	for _, entry := range ancestor.Targets {
		target, keys := entry.First, entry.Second
		if !field.isIn(target) {
			continue
		}
		hasTarget = true
		others := slices.Clone(ancestor.Subgraphs)
		others = slices.DeleteFunc(others, func(subgraph string) bool { return subgraph == target })
		var satisfied, unsatisfied []string
		for _, keyEntry := range keys {
			key, satisfying := keyEntry.First, keyEntry.Second
			if isEntity || len(satisfying) == 0 {
				if isEntity && len(others) == 0 {
					continue
				}
				unsatisfied = append(unsatisfied,
					"The entity ancestor"+plural(len(others))+" \""+ancestor.TypeName+"\" in subgraph"+
						plural(len(others))+" \""+strings.Join(others, quotationJoin)+"\""+choose(isEntity, "", " ")+
						choose(len(others) > 1, " do", " does")+" not satisfy the key field set \""+key+
						"\" to access subgraph \""+target+"\".",
				)
				continue
			}
			sources := slices.Clone(satisfying)
			sources = slices.DeleteFunc(sources, func(subgraph string) bool { return subgraph == target })
			if len(sources) == 0 {
				continue
			}
			satisfied = append(satisfied,
				"The entity ancestor \""+ancestor.TypeName+"\" in subgraph"+plural(len(sources))+" \""+
					strings.Join(sources, quotationJoin)+choose(len(sources) > 1, "\" are", "\" is")+
					" able to satisfy at least one key field set to access subgraph \""+target+
					"\", but this still does not provide a route to resolve \""+coordinates+"\".",
			)
		}
		if len(satisfied) == 0 {
			reasons = append(reasons, unsatisfied...)
		} else {
			reasons = append(reasons, satisfied...)
		}
	}
	if !hasTarget {
		reasons = append(reasons, noTargetsWithField(ancestor.TypeName, ancestor.Subgraphs, coordinates))
	}
	reasons = append(reasons, noOtherAncestors(field))
	if !isEntity {
		reasons = append(reasons, noTargetEntities(field.TypeName))
	}
	return reasons
}
