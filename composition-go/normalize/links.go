// `@link` and `@composeDirective`.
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

type coreFeature struct {
	url          string
	majorVersion int64
	minorVersion int64
}

// The path of an absolute URL.
func pathOf(url string) (string, bool) {
	url = strings.TrimFunc(url, func(character rune) bool { return character <= ' ' })
	scheme, rest, ok := strings.Cut(url, ":")
	if !ok {
		return "", false
	}
	isScheme := len(scheme) > 0 && isASCIIAlphabetic(scheme[0])
	for _, b := range []byte(scheme) {
		if !(isASCIIAlphabetic(b) || ('0' <= b && b <= '9') || b == '+' || b == '-' || b == '.') {
			isScheme = false
		}
	}
	if !isScheme {
		return "", false
	}
	if end := strings.IndexAny(rest, "?#"); end >= 0 {
		rest = rest[:end]
	}
	lowered := asciiLowercase(scheme)
	isWeb := lowered == "http" || lowered == "https" || lowered == "ws" || lowered == "wss" || lowered == "ftp"
	var authority string
	if stripped, ok := strings.CutPrefix(rest, "//"); ok {
		authority = stripped
	} else if isWeb {
		authority = strings.TrimLeft(rest, "/")
	} else {
		return rest, true
	}
	host, path := authority, ""
	if slash := strings.IndexByte(authority, '/'); slash >= 0 {
		host, path = authority[:slash], authority[slash:]
	}
	if isWeb && host == "" {
		return "", false
	}
	// A web URL always has a path.
	if isWeb && path == "" {
		return "/", true
	}
	return path, true
}

// `u8::is_ascii_alphabetic` in the Rattle code.
func isASCIIAlphabetic(b byte) bool {
	return ('a' <= b && b <= 'z') || ('A' <= b && b <= 'Z')
}

// `str::to_ascii_lowercase` in the Rattle code.
func asciiLowercase(text string) string {
	lowered := []byte(text)
	for index, b := range lowered {
		if 'A' <= b && b <= 'Z' {
			lowered[index] = b + ('a' - 'A')
		}
	}
	return string(lowered)
}

func parseVersion(version string) (int64, int64, bool) {
	stripped, ok := strings.CutPrefix(version, "v")
	if !ok {
		return 0, 0, false
	}
	major, minor, ok := strings.Cut(stripped, ".")
	if !ok {
		return 0, 0, false
	}
	isNumber := func(text string) bool {
		if text == "" {
			return false
		}
		for _, b := range []byte(text) {
			if !('0' <= b && b <= '9') {
				return false
			}
		}
		return true
	}
	if !isNumber(major) || !isNumber(minor) {
		return 0, 0, false
	}
	// Only digits are left, so parsing fails only on overflow, where the Rattle code takes `i64::MAX`.
	parse := func(text string) int64 {
		number, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return math.MaxInt64
		}
		return number
	}
	return parse(major), parse(minor), true
}

func parseFeatureURL(url string) (coreFeature, string, bool) {
	path, ok := pathOf(url)
	if !ok {
		return coreFeature{}, messages.InvalidLinkDirectiveURLError(url), false
	}
	segments := strings.Split(path, "/")
	version := segments[len(segments)-1]
	if version == "" {
		if len(segments) < 3 {
			return coreFeature{}, messages.NoPathLinkDirectiveURLError(url), false
		}
		return coreFeature{}, messages.NoVersionLinkDirectiveURLError(url), false
	}
	majorVersion, minorVersion, ok := parseVersion(version)
	if !ok {
		return coreFeature{}, messages.InvalidVersionLinkDirectiveURLError(url, version), false
	}
	if len(segments) < 3 || segments[len(segments)-2] == "" {
		return coreFeature{}, messages.NoFeatureNameLinkDirectiveURLError(url), false
	}
	return coreFeature{url: url[:len(url)-len(version)], majorVersion: majorVersion, minorVersion: minorVersion}, "", true
}

// Returns false if a `@link` is too broken to continue.
func (n *Normalizer) ReadLinks() bool {
	directives := n.Schema.Directives
	links := slices.Clone(n.DirectivesNamed(directives, syntax.Link))
	imports := subgraph.SymMap[subgraph.LinkImport]{}
	for _, link := range links {
		if link.Arguments.IsEmpty() {
			continue
		}
		if found, ok := n.readLink(&link, &imports); !ok {
			n.Errors = append(n.Errors, found...)
			return false
		}
	}
	n.Out.Imports = imports
	for _, directive := range slices.Clone(n.DirectivesNamed(directives, syntax.ComposeDirective)) {
		arguments := n.Ast.ArgumentsOf(directive.Arguments)
		if len(arguments) > 0 {
			if name, ok := subgraph.StringOf(arguments[0].Value); ok {
				n.composeDirective(name)
			}
		}
	}
	// Only imports of composed directives matter to federation.
	composed := subgraph.SymMap[subgraph.LinkImport]{}
	for position, name := range n.Out.Imports.Keys() {
		text := n.Names.Text(name)
		// `str::get(1..)`: nothing unless byte 1 starts a character.
		if len(text) < 1 || (len(text) > 1 && !utf8.RuneStart(text[1])) {
			continue
		}
		directive, ok := n.Names.Find(text[1:])
		if ok && n.Out.FederatedDirectives.Contains(directive) {
			composed.Push(name, *n.Out.Imports.ValueAt(position))
		}
	}
	n.Out.Imports = composed
	return true
}

func (n *Normalizer) readLink(link *syntax.Directive, imports *subgraph.SymMap[subgraph.LinkImport]) ([]string, bool) {
	var feature coreFeature
	hasFeature := false
	// The imported name, and the name it has in this subgraph.
	var imported [][2]syntax.Sym
	for _, argument := range n.Ast.ArgumentsOf(link.Arguments) {
		switch argument.Name {
		case syntax.URLLower:
			url := ""
			if text, ok := subgraph.StringOf(argument.Value); ok {
				url = n.Text(text)
			}
			parsed, error_, ok := parseFeatureURL(url)
			if !ok {
				return []string{error_}, false
			}
			feature, hasFeature = parsed, true
		case syntax.Import:
			value := argument.Value
			switch value.Kind {
			case syntax.ValueString, syntax.ValueBlock:
				imported = append(imported, [2]syntax.Sym{value.Sym, value.Sym})
			case syntax.ValueList:
				read, found, ok := n.readImports(n.Ast.ItemsOf(value.Span))
				if !ok {
					return found, false
				}
				imported = read
			default:
				return []string{messages.NonIterableLinkDirectiveImportError(subgraph.ValueNodeName(value))}, false
			}
		}
	}
	if !hasFeature {
		return []string{messages.NoLinkDirectiveURLError}, false
	}
	coreURL := n.Names.Intern(feature.url)
	for _, pair := range imported {
		name, localName := pair[0], pair[1]
		imports.Insert(
			localName,
			subgraph.LinkImport{
				Name:         name,
				CoreURL:      coreURL,
				MajorVersion: feature.majorVersion,
				MinorVersion: feature.minorVersion,
			},
		)
	}
	return nil, true
}

func (n *Normalizer) readImports(items []syntax.Value) ([][2]syntax.Sym, []string, bool) {
	var imported [][2]syntax.Sym
	var found []string
	for position, item := range items {
		switch item.Kind {
		case syntax.ValueString, syntax.ValueBlock:
			imported = append(imported, [2]syntax.Sym{item.Sym, item.Sym})
		case syntax.ValueObject:
			if import_, errors_, ok := n.readImport(item); ok {
				imported = append(imported, import_)
			} else {
				found = append(found, errors_...)
			}
		default:
			found = append(found, messages.InvalidSubValueLinkDirectiveImportError(int64(position)))
		}
	}
	if len(found) == 0 {
		return imported, nil, true
	}
	return nil, found, false
}

// `{ name: "@directive", as: "@other" }`
func (n *Normalizer) readImport(value syntax.Value) ([2]syntax.Sym, []string, bool) {
	if value.Kind != syntax.ValueObject {
		return [2]syntax.Sym{}, nil, false
	}
	fields := value.Span
	printed := PrintValue(n.Ast, n.Names, value)
	var found []string
	name := syntax.Empty
	rename := syntax.Empty
	for _, field := range n.Ast.ArgumentsOf(fields) {
		fieldName := n.Text(field.Name)
		text, isString := subgraph.StringOf(field.Value)
		switch {
		case field.Name == syntax.As && isString:
			rename = text
		case field.Name == syntax.Name && isString:
			name = text
		case field.Name == syntax.As || field.Name == syntax.Name:
			found = append(found, messages.InvalidFieldLinkDirectiveImportObjectError(fieldName, printed))
		default:
			found = append(found, messages.UnknownFieldLinkDirectiveImportObjectError(fieldName, printed))
		}
	}
	isDirective := func(name syntax.Sym) bool { return strings.HasPrefix(n.Text(name), "@") }
	if name == syntax.Empty {
		found = append(found, messages.NoNameFieldLinkDirectiveImportObjectError(printed))
	} else if rename != syntax.Empty && isDirective(name) != isDirective(rename) {
		found = append(found, messages.InvalidLinkDirectiveImportObjectError(n.Text(name), n.Text(rename)))
	}
	if len(found) != 0 {
		return [2]syntax.Sym{}, found, false
	}
	if rename == syntax.Empty {
		return [2]syntax.Sym{name, name}, nil, true
	}
	return [2]syntax.Sym{name, rename}, nil, true
}

// `name` starts with an `@`.
func (n *Normalizer) composeDirective(name syntax.Sym) {
	text := n.Names.Text(name)
	directiveText, ok := strings.CutPrefix(text, "@")
	if !ok {
		n.Errors = append(n.Errors, messages.NoLeadingAtComposeDirectiveNameError(text))
		return
	}
	directive, hasDirective := n.Names.Find(directiveText)
	isOneOf := hasDirective && directive == syntax.OneOf
	if isOneOf {
		n.Warn(messages.ComposedOneOfDirectiveWarning())
	} else if hasDirective {
		if _, ok := n.Builtins.Directive(directive); ok {
			n.Errors = append(n.Errors, messages.InvalidComposeDirectiveNameError(text))
			return
		}
	}
	text = n.Names.Text(name)
	position := slices.IndexFunc(n.Out.CustomDirectives, func(custom subgraph.CustomDirective) bool {
		return hasDirective && custom.Name == directive
	})
	if position < 0 {
		if isOneOf {
			oneOf, ok := n.Builtins.Directive(syntax.OneOf)
			if !ok {
				oneOf = 0
			}
			definition := n.Ast.Definitions[oneOf]
			n.Out.CustomDirectives = append(n.Out.CustomDirectives, subgraph.CustomDirective{
				Name:         syntax.OneOf,
				Description:  syntax.Description{Kind: syntax.DescriptionAbsent},
				Arguments:    definition.Members,
				Locations:    definition.Names,
				LocationBits: subgraph.LocationBits(n.Ast.NamesOf(definition.Names)),
				IsRepeatable: definition.IsRepeatable,
				IsComposed:   false,
				IsReferenced: false,
				MajorVersion: -1,
				MinorVersion: -1,
				Definition:   oneOf,
			})
			position = len(n.Out.CustomDirectives) - 1
		} else {
			n.Errors = append(n.Errors, messages.UnknownComposeDirectiveNameError(text))
			return
		}
	}
	import_, ok := n.Out.Imports.Get(name)
	if !ok {
		n.Errors = append(n.Errors, messages.UnimportedComposeDirectiveNameError(text))
		return
	}
	custom := &n.Out.CustomDirectives[position]
	custom.MajorVersion = import_.MajorVersion
	custom.MinorVersion = import_.MinorVersion
	custom.IsComposed = true
	customName := custom.Name
	n.Out.FederatedDirectives.Insert(customName, uint32(position))
}
