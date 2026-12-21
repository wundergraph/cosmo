// Entity caching: `@openfed__entityCache`, `@openfed__cacheInvalidate`, `@openfed__cachePopulate` and `@cacheTag`.
package normalize

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

// `{$namespace.reference}`
type placeholder struct {
	namespace string
	reference string
}

func isName(text string) bool {
	if len(text) == 0 {
		return false
	}
	first := text[0]
	starts := ('a' <= first && first <= 'z') || ('A' <= first && first <= 'Z') || first == '_'
	if !starts {
		return false
	}
	for _, b := range []byte(text[1:]) {
		if !(('0' <= b && b <= '9') || ('a' <= b && b <= 'z') || ('A' <= b && b <= 'Z') || b == '_') {
			return false
		}
	}
	return true
}

func parsePlaceholder(body string) (placeholder, bool) {
	stripped, ok := strings.CutPrefix(strings.TrimFunc(body, subgraph.IsSpace), "$")
	if !ok {
		return placeholder{}, false
	}
	segments := strings.Split(stripped, ".")
	for index, segment := range segments {
		segments[index] = strings.TrimFunc(segment, subgraph.IsSpace)
	}
	// `$` and the name after it belong together.
	afterDollar := strings.TrimLeftFunc(body, subgraph.IsSpace)[1:]
	first, size := utf8.DecodeRuneInString(afterDollar)
	isAdjacent := !(size > 0 && subgraph.IsSpace(first))
	if len(segments) < 2 || !isAdjacent || !allNames(segments) {
		return placeholder{}, false
	}
	return placeholder{namespace: segments[0], reference: strings.Join(segments[1:], ".")}, true
}

// `segments.iter().all(|segment| is_name(segment))` in the Rattle code.
func allNames(segments []string) bool {
	for _, segment := range segments {
		if !isName(segment) {
			return false
		}
	}
	return true
}

// Normalizes the white space within placeholders, so that formats that mean the same are equal.
func parseFormat(format string, messages_ *[]string) (string, []placeholder) {
	var normalized strings.Builder
	var placeholders []placeholder
	hasUnpairedBrace := false
	rest := format
	for {
		close_ := strings.IndexByte(rest, '}')
		if close_ < 0 {
			break
		}
		open := strings.LastIndexByte(rest[:close_], '{')
		if open < 0 {
			hasUnpairedBrace = true
			normalized.WriteString(rest[:close_+1])
			rest = rest[close_+1:]
			continue
		}
		hasUnpairedBrace = hasUnpairedBrace || strings.Contains(rest[:open], "{")
		normalized.WriteString(rest[:open])
		body := rest[open+1 : close_]
		if placeholder, ok := parsePlaceholder(body); ok {
			normalized.WriteString("{$" + placeholder.namespace + "." + placeholder.reference + "}")
			placeholders = append(placeholders, placeholder)
		} else {
			*messages_ = append(*messages_, messages.InvalidCacheTagPlaceholderErrorMessage(body))
			normalized.WriteString(rest[open : close_+1])
		}
		rest = rest[close_+1:]
	}
	normalized.WriteString(rest)
	if hasUnpairedBrace || strings.Contains(rest, "{") {
		*messages_ = append(*messages_, messages.InvalidCacheTagBraceErrorMessage(format))
	}
	return normalized.String(), placeholders
}

func (n *Normalizer) invalidCacheDirective(directive syntax.Sym, coordinates string, message string) {
	error_ := messages.InvalidDirectiveError(n.Text(directive), coordinates, "1st", []string{message})
	n.Errors = append(n.Errors, error_)
}

func (n *Normalizer) caching(typeName syntax.Sym, isRoot bool) *subgraph.EntityCaching {
	details := n.Out.Configuration(typeName, isRoot).DetailsMut()
	if !details.HasCaching {
		details.Caching = subgraph.EntityCaching{}
		details.HasCaching = true
	}
	return &details.Caching
}

func (n *Normalizer) CollectEntityCache(definition *subgraph.TypeDef) {
	if !subgraph.Has(definition.Known, syntax.OpenfedEntityCache) {
		return
	}
	name := definition.Name
	if !n.Out.Keys.Contains(name) {
		typeName := n.Text(name)
		message := messages.EntityCacheWithoutKeyErrorMessage(typeName)
		n.invalidCacheDirective(syntax.OpenfedEntityCache, typeName, message)
		return
	}
	if n.EntityCaches.Contains(name) {
		return
	}
	cache := subgraph.EntityCache{
		TypeName:       name,
		MaxAge:         0.0,
		NotFoundTTL:    0.0,
		IncludeHeaders: false,
		PartialLoad:    false,
		ShadowMode:     false,
	}
	arguments := n.DirectivesNamed(definition.Directives, syntax.OpenfedEntityCache)[0].Arguments
	for _, argument := range n.Ast.ArgumentsOf(arguments) {
		value := argument.Value
		switch {
		case argument.Name == syntax.MaxAge && value.Kind == syntax.ValueInt:
			cache.MaxAge = subgraph.Integer(n.Text(value.Sym))
		case argument.Name == syntax.NegativeCacheTTL && value.Kind == syntax.ValueInt:
			cache.NotFoundTTL = subgraph.Integer(n.Text(value.Sym))
		case argument.Name == syntax.IncludeHeaders && value.Kind == syntax.ValueBoolean:
			cache.IncludeHeaders = value.Bool
		case argument.Name == syntax.PartialCacheLoad && value.Kind == syntax.ValueBoolean:
			cache.PartialLoad = value.Bool
		case argument.Name == syntax.ShadowMode && value.Kind == syntax.ValueBoolean:
			cache.ShadowMode = value.Bool
		}
	}
	typeName := n.Text(name)
	if cache.MaxAge <= 0.0 {
		// Rust's `f64::to_string`: the shortest digits that read back the same, never an exponent.
		message := messages.MaxAgeNotPositiveIntegerErrorMessage(strconv.FormatFloat(cache.MaxAge, 'f', -1, 64))
		n.invalidCacheDirective(syntax.OpenfedEntityCache, typeName, message)
	}
	if cache.NotFoundTTL < 0.0 {
		// `as i64` saturates.
		notFoundTTL := int64(math.MinInt64)
		if cache.NotFoundTTL > -9223372036854775808.0 {
			notFoundTTL = int64(cache.NotFoundTTL)
		}
		message :=
			messages.NegativeCacheTTLNotNonNegativeIntegerErrorMessage(notFoundTTL)
		n.invalidCacheDirective(syntax.OpenfedEntityCache, typeName, message)
	}
	if cache.MaxAge <= 0.0 || cache.NotFoundTTL < 0.0 {
		return
	}
	n.EntityCaches.Push(name, cache)
	caching := n.caching(name, true)
	caching.Entities = append(caching.Entities, cache)
}

// Directives by which a mutation or subscription writes to the cache.
func (n *Normalizer) ReadCacheWrites(field *subgraph.Field) {
	invalidates := n.readCacheWrite(field, syntax.OpenfedCacheInvalidate)
	populates := n.readCacheWrite(field, syntax.OpenfedCachePopulate)
	if invalidates && populates {
		coordinates := n.Coordinates(field.Parent, field.Node.Name)
		n.Errors = append(n.Errors, messages.InvalidMutuallyExclusiveCacheDirectivesError(coordinates))
	}
}

// Returns whether the field has the directive.
func (n *Normalizer) readCacheWrite(field *subgraph.Field, directive syntax.Sym) bool {
	if !subgraph.Has(field.Node.Known, directive) {
		return false
	}
	coordinates := n.Coordinates(field.Parent, field.Node.Name)
	operation, ok := n.Out.OperationOf(field.Parent)
	if !ok || operation == subgraph.OperationQuery {
		message := messages.InvalidMutationOrSubscriptionFieldCoordsErrorMessage(coordinates)
		n.invalidCacheDirective(directive, coordinates, message)
		return true
	}
	entity := field.Node.OfType.Name
	cache, ok := n.EntityCaches.Get(entity)
	if !ok {
		message := messages.InvalidEntityReturnTypeErrorMessage(coordinates, n.Text(entity))
		n.invalidCacheDirective(directive, coordinates, message)
		return true
	}
	write := subgraph.CacheWrite{Entity: entity, Field: field.Node.Name, Operation: operation, MaxAge: cache.MaxAge}
	if directive == syntax.OpenfedCacheInvalidate {
		caching := n.caching(field.FederatedParent, false)
		caching.Invalidations = append(caching.Invalidations, write)
		return true
	}
	arguments := n.DirectivesNamed(field.Node.Directives, directive)[0].Arguments
	if given := n.Ast.ArgumentsOf(arguments); len(given) > 0 {
		maxAge := given[0]
		text := "null"
		if maxAge.Value.Kind == syntax.ValueInt {
			text = n.Text(maxAge.Value.Sym)
		}
		if text == "null" {
			write.MaxAge = 0.0
		} else {
			write.MaxAge = subgraph.Integer(text)
		}
		if write.MaxAge <= 0.0 {
			message := messages.MaxAgeNotPositiveIntegerErrorMessage(text)
			n.invalidCacheDirective(directive, coordinates, message)
			return true
		}
	}
	caching := n.caching(field.FederatedParent, false)
	caching.Populations = append(caching.Populations, write)
	return true
}

func (n *Normalizer) ReadCacheTags(position int) {
	field := n.Out.Fields[position]
	if !subgraph.Has(field.Node.Known, syntax.CacheTag) {
		return
	}
	coordinates := n.Coordinates(field.Parent, field.Node.Name)
	operation, ok := n.Out.OperationOf(field.Parent)
	switch {
	case ok && operation == subgraph.OperationQuery:
	case ok:
		n.Warn(messages.UnsupportedCacheTagLocationWarning(coordinates))
		return
	default:
		message := messages.NonRootFieldCacheTagErrorMessage()
		n.invalidCacheDirective(syntax.CacheTag, coordinates, message)
		return
	}
	tags := subgraph.CacheTags{}
	directives := slices.Clone(n.DirectivesNamed(field.Node.Directives, syntax.CacheTag))
	for number, directive := range directives {
		arguments := n.Ast.ArgumentsOf(directive.Arguments)
		at := slices.IndexFunc(arguments, func(argument syntax.Argument) bool { return argument.Name == syntax.Format })
		if at < 0 {
			continue
		}
		formatSym, ok := subgraph.StringOf(arguments[at].Value)
		if !ok {
			continue
		}
		var messages_ []string
		format := n.Text(formatSym)
		if strings.TrimFunc(format, subgraph.IsSpace) == "" {
			messages_ = append(messages_, messages.BlankCacheTagFormatErrorMessage())
		}
		normalized, placeholders := parseFormat(format, &messages_)
		for _, placeholder := range placeholders {
			if message, ok := n.checkPlaceholder(&field, &placeholder); !ok {
				messages_ = append(messages_, message)
			}
		}
		if len(messages_) != 0 {
			var distinct []string
			for _, message := range messages_ {
				if message != "" && !slices.Contains(distinct, message) {
					distinct = append(distinct, message)
				}
			}
			if len(distinct) != 0 {
				error_ :=
					messages.InvalidDirectiveError("cacheTag", coordinates, subgraph.Ordinal(number+1), distinct)
				n.Errors = append(n.Errors, error_)
			}
			continue
		}
		normalized_ := n.Names.Intern(normalized)
		tags.Formats.Insert(normalized_)
		for _, placeholder := range placeholders {
			reference := n.Names.Intern(placeholder.reference)
			tags.References.Insert(reference)
		}
	}
	if tags.Formats.IsEmpty() {
		return
	}
	caching := n.caching(field.FederatedParent, false)
	for _, format := range tags.Formats.AsSlice() {
		caching.Tags = append(caching.Tags, [2]syntax.Sym{field.Node.Name, format})
	}
	n.Out.Fields[position].CacheTags = uint32(len(n.Out.CacheTags))
	n.Out.CacheTags = append(n.Out.CacheTags, tags)
}

// The message is empty if the cause is reported without the directive too.
func (n *Normalizer) checkPlaceholder(field *subgraph.Field, placeholder *placeholder) (string, bool) {
	if placeholder.namespace != "args" {
		return messages.UnsupportedFieldCacheTagNamespaceErrorMessage(placeholder.namespace), false
	}
	reference := placeholder.reference
	value, message, ok := n.resolveReference(field, reference)
	if !ok {
		return message, false
	}
	ofType := value.OfType
	isLeaf := subgraph.IsBaseScalar(ofType.Name)
	if !isLeaf {
		if definition, ok := n.TypeNamed(ofType.Name); ok {
			isLeaf = definition.Kind == syntax.KindScalar || definition.Kind == syntax.KindEnum
		} else {
			isLeaf = true
		}
	}
	if ofType.Lists == 0 && isLeaf {
		return "", true
	}
	return messages.InvalidCacheTagArgumentTypeErrorMessage(reference, n.TypeText(ofType)), false
}

// Follows a path from an argument through input fields.
func (n *Normalizer) resolveReference(field *subgraph.Field, reference string) (syntax.Member, string, bool) {
	segments := strings.Split(reference, ".")
	arguments := n.Ast.MembersOf(field.Node.Arguments)
	at := slices.IndexFunc(arguments, func(argument syntax.Member) bool { return n.Text(argument.Name) == segments[0] })
	if at < 0 {
		return syntax.Member{}, messages.UndefinedCacheTagArgumentErrorMessage(reference), false
	}
	current := arguments[at]
	for at := 1; at < len(segments); at++ {
		segment := segments[at]
		typeName := current.OfType.Name
		named, hasNamed := n.TypeNamed(typeName)
		if !hasNamed && !subgraph.IsBaseScalar(typeName) {
			return syntax.Member{}, "", false
		}
		isInput := hasNamed && named.Kind == syntax.KindInput
		if current.OfType.Lists > 0 || !isInput {
			return syntax.Member{}, messages.InvalidCacheTagReferenceErrorMessage(
				reference,
				n.TypeText(current.OfType),
				strings.Join(segments[:at], "."),
			), false
		}
		found, ok := 0, false
		if segment_, isKnown := n.Names.Find(segment); isKnown {
			found, ok = n.FindMember(typeName, segment_)
		}
		if !ok {
			return syntax.Member{}, messages.UndefinedCacheTagInputFieldErrorMessage(
				segment,
				n.Text(typeName),
				reference,
			), false
		}
		current = n.Ast.Members[found]
	}
	return current, "", true
}
