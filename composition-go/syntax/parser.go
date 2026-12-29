// Parses GraphQL documents into an `Ast`. The grammar and the error messages are those of graphql-js 16.
package syntax

// Appends the definitions of `source` to `ast` and returns their range.
func Parse(source string, interner *Interner, ast *Ast) (Span, string, bool) {
	parser := &parser{
		lexer:      NewLexer(source),
		token:      Token{Kind: TokenKindEnd, Text: Empty},
		hasAhead:   false,
		interner:   interner,
		ast:        ast,
		arguments_: nil,
		items:      nil,
		members:    nil,
		selections: nil,
	}
	start := uint32(len(parser.ast.Definitions))
	if err, ok := parser.advance(); !ok {
		return Span{}, err, false
	}
	for {
		definition, err, ok := parser.definition()
		if !ok {
			return Span{}, err, false
		}
		parser.ast.Definitions = append(parser.ast.Definitions, definition)
		if parser.token.Kind == TokenKindEnd {
			return Span{Start: start, End: uint32(len(parser.ast.Definitions))}, "", true
		}
	}
}

type parser struct {
	lexer    Lexer
	token    Token
	ahead    Token
	hasAhead bool
	interner *Interner
	ast      *Ast
	// Lists that aren't complete yet. A list moves to the tree at its end, so that nested lists come first
	// and every list is contiguous.
	arguments_ []Argument
	items      []Value
	members    []Member
	selections []Selection
}

func complete[T any](pending *[]T, start int, target *[]T) Span {
	first := uint32(len(*target))
	reserve(target, len(*pending)-start)
	*target = append(*target, (*pending)[start:]...)
	*pending = (*pending)[:start]
	return Span{Start: first, End: uint32(len(*target))}
}

func (p *parser) advance() (string, bool) {
	if p.hasAhead {
		p.hasAhead = false
		p.token = p.ahead
	} else {
		token, err, ok := p.lexer.Next(p.interner)
		if !ok {
			return err, false
		}
		p.token = token
	}
	return "", true
}

func (p *parser) lookAhead() (Token, string, bool) {
	if p.hasAhead {
		return p.ahead, "", true
	}
	token, err, ok := p.lexer.Next(p.interner)
	if !ok {
		return Token{}, err, false
	}
	p.ahead = token
	p.hasAhead = true
	return token, "", true
}

func (p *parser) unexpected(token Token) string {
	return "Unexpected " + Describe(token, p.interner) + "."
}

func (p *parser) peek(kind TokenKind) bool {
	return p.token.Kind == kind
}

func (p *parser) expect(kind TokenKind) (Token, string, bool) {
	token := p.token
	if token.Kind != kind {
		return Token{}, "Expected " + kind.Label() + ", found " + Describe(token, p.interner) + ".", false
	}
	if err, ok := p.advance(); !ok {
		return Token{}, err, false
	}
	return token, "", true
}

func (p *parser) accept(kind TokenKind) (bool, string, bool) {
	if p.token.Kind != kind {
		return false, "", true
	}
	if err, ok := p.advance(); !ok {
		return false, err, false
	}
	return true, "", true
}

func (p *parser) expectKeyword(keyword Sym) (string, bool) {
	accepted, err, ok := p.acceptKeyword(keyword)
	if !ok {
		return err, false
	}
	if accepted {
		return "", true
	}
	return "Expected \"" + p.interner.Text(keyword) + "\", found " + Describe(p.token, p.interner) + ".", false
}

func (p *parser) acceptKeyword(keyword Sym) (bool, string, bool) {
	if p.token.Kind != TokenKindName || p.token.Text != keyword {
		return false, "", true
	}
	if err, ok := p.advance(); !ok {
		return false, err, false
	}
	return true, "", true
}

func (p *parser) name() (Sym, string, bool) {
	token, err, ok := p.expect(TokenKindName)
	if !ok {
		return 0, err, false
	}
	return token.Text, "", true
}

func (p *parser) definition() (Definition, string, bool) {
	if p.peek(TokenKindBraceOpen) {
		return p.operation()
	}
	hasDescription := p.peek(TokenKindString) || p.peek(TokenKindBlockString)
	keyword := p.token
	if hasDescription {
		var err string
		var ok bool
		if keyword, err, ok = p.lookAhead(); !ok {
			return Definition{}, err, false
		}
	}
	if keyword.Kind != TokenKindName {
		return Definition{}, p.unexpected(keyword), false
	}
	if kind, ok := definitionKind(keyword.Text); ok {
		return p.typeSystemDefinition(kind)
	}
	if hasDescription {
		return Definition{}, "Unexpected description, descriptions are supported only on type definitions.", false
	}
	switch keyword.Text {
	case QueryKeyword, MutationKeyword, SubscriptionKeyword:
		return p.operation()
	case FragmentKeyword:
		return p.fragmentDefinition()
	case ExtendKeyword:
		extended, err, ok := p.lookAhead()
		if !ok {
			return Definition{}, err, false
		}
		var kind Kind
		hasKind := false
		if extended.Kind == TokenKindName {
			kind, hasKind = definitionKind(extended.Text)
		}
		if hasKind && kind != KindDirective {
			return p.extension(kind)
		}
		return Definition{}, p.unexpected(extended), false
	default:
		return Definition{}, p.unexpected(keyword), false
	}
}

func (p *parser) description() (Description, string, bool) {
	token := p.token
	switch token.Kind {
	case TokenKindString:
		if err, ok := p.advance(); !ok {
			return Description{}, err, false
		}
		return Description{Kind: DescriptionString, Sym: token.Text}, "", true
	case TokenKindBlockString:
		if err, ok := p.advance(); !ok {
			return Description{}, err, false
		}
		return Description{Kind: DescriptionBlock, Sym: token.Text}, "", true
	default:
		return Description{Kind: DescriptionAbsent}, "", true
	}
}

func (p *parser) typeSystemDefinition(kind Kind) (Definition, string, bool) {
	definition := NewDefinition(kind)
	var err string
	var ok bool
	if definition.Description, err, ok = p.description(); !ok {
		return Definition{}, err, false
	}
	if err, ok = p.advance(); !ok {
		return Definition{}, err, false
	}
	switch kind {
	case KindSchema:
		if definition.Directives, err, ok = p.directives(true); !ok {
			return Definition{}, err, false
		}
		if _, err, ok = p.expect(TokenKindBraceOpen); !ok {
			return Definition{}, err, false
		}
		if definition.Members, err, ok = p.operationTypes(); !ok {
			return Definition{}, err, false
		}
	case KindDirective:
		if _, err, ok = p.expect(TokenKindAt); !ok {
			return Definition{}, err, false
		}
		if definition.Name, err, ok = p.name(); !ok {
			return Definition{}, err, false
		}
		if definition.Members, err, ok = p.argumentDefinitions(); !ok {
			return Definition{}, err, false
		}
		if definition.IsRepeatable, err, ok = p.acceptKeyword(RepeatableKeyword); !ok {
			return Definition{}, err, false
		}
		if err, ok = p.expectKeyword(OnKeyword); !ok {
			return Definition{}, err, false
		}
		if definition.Names, err, ok = p.directiveLocations(); !ok {
			return Definition{}, err, false
		}
	default:
		if err, ok = p.typeBody(&definition); !ok {
			return Definition{}, err, false
		}
	}
	definition.Known = p.ast.KnownDirectives(definition.Directives)
	return definition, "", true
}

func (p *parser) extension(kind Kind) (Definition, string, bool) {
	definition := NewDefinition(kind)
	definition.IsExtension = true
	var err string
	var ok bool
	if err, ok = p.advance(); !ok {
		return Definition{}, err, false
	}
	if err, ok = p.advance(); !ok {
		return Definition{}, err, false
	}
	if kind == KindSchema {
		if definition.Directives, err, ok = p.directives(true); !ok {
			return Definition{}, err, false
		}
		accepted, err, ok := p.accept(TokenKindBraceOpen)
		if !ok {
			return Definition{}, err, false
		}
		if accepted {
			if definition.Members, err, ok = p.operationTypes(); !ok {
				return Definition{}, err, false
			}
		}
	} else {
		if err, ok = p.typeBody(&definition); !ok {
			return Definition{}, err, false
		}
	}
	definition.Known = p.ast.KnownDirectives(definition.Directives)
	if definition.Directives.IsEmpty() && definition.Members.IsEmpty() && definition.Names.IsEmpty() {
		return Definition{}, p.unexpected(p.token), false
	}
	return definition, "", true
}

// What follows the keyword of a type definition or extension.
func (p *parser) typeBody(definition *Definition) (string, bool) {
	var err string
	var ok bool
	if definition.Name, err, ok = p.name(); !ok {
		return err, false
	}
	if definition.Kind == KindObject || definition.Kind == KindInterface {
		accepted, err, ok := p.acceptKeyword(ImplementsKeyword)
		if !ok {
			return err, false
		}
		if accepted {
			if definition.Names, err, ok = p.delimitedNames(TokenKindAmpersand); !ok {
				return err, false
			}
		}
	}
	if definition.Directives, err, ok = p.directives(true); !ok {
		return err, false
	}
	switch definition.Kind {
	case KindUnion:
		accepted, err, ok := p.accept(TokenKindEquals)
		if !ok {
			return err, false
		}
		if accepted {
			if definition.Names, err, ok = p.delimitedNames(TokenKindPipe); !ok {
				return err, false
			}
		}
	case KindObject, KindInterface, KindEnum, KindInput:
		accepted, err, ok := p.accept(TokenKindBraceOpen)
		if !ok {
			return err, false
		}
		if accepted {
			start := len(p.members)
			for {
				var member Member
				switch definition.Kind {
				case KindEnum:
					member, err, ok = p.enumValue()
				case KindInput:
					member, err, ok = p.inputValue()
				default:
					member, err, ok = p.field()
				}
				if !ok {
					return err, false
				}
				p.members = append(p.members, member)
				closed, err, ok := p.accept(TokenKindBraceClose)
				if !ok {
					return err, false
				}
				if closed {
					break
				}
			}
			isComposite := definition.Kind == KindObject || definition.Kind == KindInterface
			target := &p.ast.Members
			if isComposite {
				target = &p.ast.Fields
			}
			definition.Members = complete(&p.members, start, target)
		}
	default:
	}
	return "", true
}

func (p *parser) delimitedNames(delimiter TokenKind) (Span, string, bool) {
	start := uint32(len(p.ast.Names))
	if _, err, ok := p.accept(delimiter); !ok {
		return Span{}, err, false
	}
	for {
		name, err, ok := p.name()
		if !ok {
			return Span{}, err, false
		}
		p.ast.Names = append(p.ast.Names, name)
		accepted, err, ok := p.accept(delimiter)
		if !ok {
			return Span{}, err, false
		}
		if !accepted {
			return Span{Start: start, End: uint32(len(p.ast.Names))}, "", true
		}
	}
}

func (p *parser) directiveLocations() (Span, string, bool) {
	start := uint32(len(p.ast.Names))
	if _, err, ok := p.accept(TokenKindPipe); !ok {
		return Span{}, err, false
	}
	for {
		token := p.token
		name, err, ok := p.name()
		if !ok {
			return Span{}, err, false
		}
		if !isDirectiveLocation(p.interner.Text(name)) {
			return Span{}, p.unexpected(token), false
		}
		p.ast.Names = append(p.ast.Names, name)
		accepted, err, ok := p.accept(TokenKindPipe)
		if !ok {
			return Span{}, err, false
		}
		if !accepted {
			return Span{Start: start, End: uint32(len(p.ast.Names))}, "", true
		}
	}
}

func (p *parser) operationTypes() (Span, string, bool) {
	start := len(p.members)
	for {
		operation, err, ok := p.operationType()
		if !ok {
			return Span{}, err, false
		}
		if _, err, ok = p.expect(TokenKindColon); !ok {
			return Span{}, err, false
		}
		rootType, err, ok := p.name()
		if !ok {
			return Span{}, err, false
		}
		p.members = append(p.members, Member{
			Description: Description{Kind: DescriptionAbsent},
			Name:        operation,
			OfType:      TypeNamed(rootType),
			Default:     Value{Kind: ValueAbsent},
			Arguments:   SpanEmpty,
			Directives:  SpanEmpty,
			Known:       0,
		})
		closed, err, ok := p.accept(TokenKindBraceClose)
		if !ok {
			return Span{}, err, false
		}
		if closed {
			return complete(&p.members, start, &p.ast.Members), "", true
		}
	}
}

func (p *parser) operationType() (Sym, string, bool) {
	token, err, ok := p.expect(TokenKindName)
	if !ok {
		return 0, err, false
	}
	switch token.Text {
	case QueryKeyword, MutationKeyword, SubscriptionKeyword:
		return token.Text, "", true
	default:
		return 0, p.unexpected(token), false
	}
}

func (p *parser) field() (Member, string, bool) {
	description, err, ok := p.description()
	if !ok {
		return Member{}, err, false
	}
	name, err, ok := p.name()
	if !ok {
		return Member{}, err, false
	}
	arguments, err, ok := p.argumentDefinitions()
	if !ok {
		return Member{}, err, false
	}
	if _, err, ok = p.expect(TokenKindColon); !ok {
		return Member{}, err, false
	}
	ofType, err, ok := p.typeReference()
	if !ok {
		return Member{}, err, false
	}
	directives, err, ok := p.directives(true)
	if !ok {
		return Member{}, err, false
	}
	known := p.ast.KnownDirectives(directives)
	return Member{Description: description, Name: name, OfType: ofType, Default: Value{Kind: ValueAbsent}, Arguments: arguments, Directives: directives, Known: known}, "", true
}

func (p *parser) argumentDefinitions() (Span, string, bool) {
	accepted, err, ok := p.accept(TokenKindParenOpen)
	if !ok {
		return Span{}, err, false
	}
	if !accepted {
		return SpanEmpty, "", true
	}
	start := len(p.members)
	for {
		member, err, ok := p.inputValue()
		if !ok {
			return Span{}, err, false
		}
		p.members = append(p.members, member)
		closed, err, ok := p.accept(TokenKindParenClose)
		if !ok {
			return Span{}, err, false
		}
		if closed {
			return complete(&p.members, start, &p.ast.Members), "", true
		}
	}
}

func (p *parser) inputValue() (Member, string, bool) {
	description, err, ok := p.description()
	if !ok {
		return Member{}, err, false
	}
	name, err, ok := p.name()
	if !ok {
		return Member{}, err, false
	}
	if _, err, ok = p.expect(TokenKindColon); !ok {
		return Member{}, err, false
	}
	ofType, err, ok := p.typeReference()
	if !ok {
		return Member{}, err, false
	}
	accepted, err, ok := p.accept(TokenKindEquals)
	if !ok {
		return Member{}, err, false
	}
	default_ := Value{Kind: ValueAbsent}
	if accepted {
		if default_, err, ok = p.value(true); !ok {
			return Member{}, err, false
		}
	}
	directives, err, ok := p.directives(true)
	if !ok {
		return Member{}, err, false
	}
	known := p.ast.KnownDirectives(directives)
	return Member{Description: description, Name: name, OfType: ofType, Default: default_, Arguments: SpanEmpty, Directives: directives, Known: known}, "", true
}

func (p *parser) enumValue() (Member, string, bool) {
	description, err, ok := p.description()
	if !ok {
		return Member{}, err, false
	}
	token := p.token
	// A quoted "true" is no name either, but graphql-js checks the text alone and reports it as reserved.
	if token.Text == TrueKeyword || token.Text == FalseKeyword || token.Text == NullKeyword {
		return Member{}, Describe(token, p.interner) + " is reserved and cannot be used for an enum value.", false
	}
	name, err, ok := p.name()
	if !ok {
		return Member{}, err, false
	}
	directives, err, ok := p.directives(true)
	if !ok {
		return Member{}, err, false
	}
	return Member{
		Description: description,
		Name:        name,
		OfType:      TypeNamed(Empty),
		Default:     Value{Kind: ValueAbsent},
		Arguments:   SpanEmpty,
		Directives:  directives,
		Known:       p.ast.KnownDirectives(directives),
	}, "", true
}

func (p *parser) typeReference() (Type, string, bool) {
	accepted, err, ok := p.accept(TokenKindBracketOpen)
	if !ok {
		return Type{}, err, false
	}
	if !accepted {
		name, err, ok := p.name()
		if !ok {
			return Type{}, err, false
		}
		named := TypeNamed(name)
		bang, err, ok := p.accept(TokenKindBang)
		if !ok {
			return Type{}, err, false
		}
		if bang {
			named.Required = 1
		}
		return named, "", true
	}
	ofType, err, ok := p.typeReference()
	if !ok {
		return Type{}, err, false
	}
	if _, err, ok = p.expect(TokenKindBracketClose); !ok {
		return Type{}, err, false
	}
	if ofType.Lists >= 30 {
		ofType.TooDeep = true
	} else {
		ofType.Lists += 1
		ofType.Required <<= 1
	}
	bang, err, ok := p.accept(TokenKindBang)
	if !ok {
		return Type{}, err, false
	}
	if bang {
		ofType.Required |= 1
	}
	return ofType, "", true
}

func (p *parser) directives(isConstant bool) (Span, string, bool) {
	start := uint32(len(p.ast.Directives))
	for p.peek(TokenKindAt) {
		if err, ok := p.advance(); !ok {
			return Span{}, err, false
		}
		name, err, ok := p.name()
		if !ok {
			return Span{}, err, false
		}
		arguments, err, ok := p.arguments(isConstant)
		if !ok {
			return Span{}, err, false
		}
		p.ast.Directives = append(p.ast.Directives, Directive{Name: name, Arguments: arguments})
	}
	return Span{Start: start, End: uint32(len(p.ast.Directives))}, "", true
}

func (p *parser) arguments(isConstant bool) (Span, string, bool) {
	accepted, err, ok := p.accept(TokenKindParenOpen)
	if !ok {
		return Span{}, err, false
	}
	if !accepted {
		return SpanEmpty, "", true
	}
	start := len(p.arguments_)
	for {
		if err, ok := p.argument(isConstant); !ok {
			return Span{}, err, false
		}
		closed, err, ok := p.accept(TokenKindParenClose)
		if !ok {
			return Span{}, err, false
		}
		if closed {
			return complete(&p.arguments_, start, &p.ast.Arguments), "", true
		}
	}
}

func (p *parser) argument(isConstant bool) (string, bool) {
	name, err, ok := p.name()
	if !ok {
		return err, false
	}
	if _, err, ok = p.expect(TokenKindColon); !ok {
		return err, false
	}
	value, err, ok := p.value(isConstant)
	if !ok {
		return err, false
	}
	p.arguments_ = append(p.arguments_, Argument{Name: name, Value: value})
	return "", true
}

func (p *parser) value(isConstant bool) (Value, string, bool) {
	token := p.token
	var value Value
	switch token.Kind {
	case TokenKindBracketOpen:
		if err, ok := p.advance(); !ok {
			return Value{}, err, false
		}
		start := len(p.items)
		for {
			closed, err, ok := p.accept(TokenKindBracketClose)
			if !ok {
				return Value{}, err, false
			}
			if closed {
				break
			}
			item, err, ok := p.value(isConstant)
			if !ok {
				return Value{}, err, false
			}
			p.items = append(p.items, item)
		}
		return Value{Kind: ValueList, Span: complete(&p.items, start, &p.ast.Items)}, "", true
	case TokenKindBraceOpen:
		if err, ok := p.advance(); !ok {
			return Value{}, err, false
		}
		start := len(p.arguments_)
		for {
			closed, err, ok := p.accept(TokenKindBraceClose)
			if !ok {
				return Value{}, err, false
			}
			if closed {
				break
			}
			if err, ok := p.argument(isConstant); !ok {
				return Value{}, err, false
			}
		}
		return Value{Kind: ValueObject, Span: complete(&p.arguments_, start, &p.ast.Arguments)}, "", true
	case TokenKindDollar:
		if err, ok := p.advance(); !ok {
			return Value{}, err, false
		}
		if !isConstant {
			name, err, ok := p.name()
			if !ok {
				return Value{}, err, false
			}
			return Value{Kind: ValueVariable, Sym: name}, "", true
		}
		if p.token.Kind == TokenKindName {
			return Value{}, "Unexpected variable \"$" + p.interner.Text(p.token.Text) + "\" in constant value.", false
		}
		return Value{}, p.unexpected(token), false
	case TokenKindInt:
		value = Value{Kind: ValueInt, Sym: token.Text}
	case TokenKindFloat:
		value = Value{Kind: ValueFloat, Sym: token.Text}
	case TokenKindString:
		value = Value{Kind: ValueString, Sym: token.Text}
	case TokenKindBlockString:
		value = Value{Kind: ValueBlock, Sym: token.Text}
	case TokenKindName:
		switch name := token.Text; name {
		case TrueKeyword:
			value = Value{Kind: ValueBoolean, Bool: true}
		case FalseKeyword:
			value = Value{Kind: ValueBoolean, Bool: false}
		case NullKeyword:
			value = Value{Kind: ValueNull}
		default:
			value = Value{Kind: ValueEnum, Sym: name}
		}
	default:
		return Value{}, p.unexpected(token), false
	}
	if err, ok := p.advance(); !ok {
		return Value{}, err, false
	}
	return value, "", true
}

func (p *parser) operation() (Definition, string, bool) {
	definition := NewDefinition(KindOperation)
	var err string
	var ok bool
	if !p.peek(TokenKindBraceOpen) {
		if _, err, ok = p.operationType(); !ok {
			return Definition{}, err, false
		}
		if p.peek(TokenKindName) {
			if definition.Name, err, ok = p.name(); !ok {
				return Definition{}, err, false
			}
		}
		accepted, err, ok := p.accept(TokenKindParenOpen)
		if !ok {
			return Definition{}, err, false
		}
		if accepted {
			for {
				if err, ok := p.variableDefinition(); !ok {
					return Definition{}, err, false
				}
				closed, err, ok := p.accept(TokenKindParenClose)
				if !ok {
					return Definition{}, err, false
				}
				if closed {
					break
				}
			}
		}
		if definition.Directives, err, ok = p.directives(false); !ok {
			return Definition{}, err, false
		}
	}
	if definition.Selections, err, ok = p.selectionSet(); !ok {
		return Definition{}, err, false
	}
	return definition, "", true
}

// Composition has no use for variables, so only their syntax is checked.
func (p *parser) variableDefinition() (string, bool) {
	if _, err, ok := p.expect(TokenKindDollar); !ok {
		return err, false
	}
	if _, err, ok := p.name(); !ok {
		return err, false
	}
	if _, err, ok := p.expect(TokenKindColon); !ok {
		return err, false
	}
	if _, err, ok := p.typeReference(); !ok {
		return err, false
	}
	accepted, err, ok := p.accept(TokenKindEquals)
	if !ok {
		return err, false
	}
	if accepted {
		if _, err, ok := p.value(true); !ok {
			return err, false
		}
	}
	if _, err, ok := p.directives(true); !ok {
		return err, false
	}
	return "", true
}

func (p *parser) fragmentDefinition() (Definition, string, bool) {
	definition := NewDefinition(KindFragment)
	var err string
	var ok bool
	if err, ok = p.advance(); !ok {
		return Definition{}, err, false
	}
	if definition.Name, err, ok = p.fragmentName(); !ok {
		return Definition{}, err, false
	}
	if err, ok = p.expectKeyword(OnKeyword); !ok {
		return Definition{}, err, false
	}
	if _, err, ok = p.name(); !ok {
		return Definition{}, err, false
	}
	if definition.Directives, err, ok = p.directives(false); !ok {
		return Definition{}, err, false
	}
	if definition.Selections, err, ok = p.selectionSet(); !ok {
		return Definition{}, err, false
	}
	return definition, "", true
}

func (p *parser) fragmentName() (Sym, string, bool) {
	if p.token.Text == OnKeyword {
		return 0, p.unexpected(p.token), false
	}
	return p.name()
}

func (p *parser) selectionSet() (Span, string, bool) {
	if _, err, ok := p.expect(TokenKindBraceOpen); !ok {
		return Span{}, err, false
	}
	start := len(p.selections)
	for {
		selection, err, ok := p.selection()
		if !ok {
			return Span{}, err, false
		}
		p.selections = append(p.selections, selection)
		closed, err, ok := p.accept(TokenKindBraceClose)
		if !ok {
			return Span{}, err, false
		}
		if closed {
			return complete(&p.selections, start, &p.ast.Selections), "", true
		}
	}
}

func (p *parser) selection() (Selection, string, bool) {
	selection := Selection{
		Kind:       SelectionKindField,
		Alias:      Empty,
		Name:       Empty,
		Arguments:  SpanEmpty,
		Directives: SpanEmpty,
		Selections: SpanEmpty,
	}
	var err string
	var ok bool
	spread, err, ok := p.accept(TokenKindSpread)
	if !ok {
		return Selection{}, err, false
	}
	if spread {
		hasCondition, err, ok := p.acceptKeyword(OnKeyword)
		if !ok {
			return Selection{}, err, false
		}
		if !hasCondition && p.peek(TokenKindName) {
			selection.Kind = SelectionKindFragmentSpread
			if selection.Name, err, ok = p.fragmentName(); !ok {
				return Selection{}, err, false
			}
			if selection.Directives, err, ok = p.directives(false); !ok {
				return Selection{}, err, false
			}
			return selection, "", true
		}
		selection.Kind = SelectionKindInlineFragment
		if hasCondition {
			if selection.Name, err, ok = p.name(); !ok {
				return Selection{}, err, false
			}
		}
		if selection.Directives, err, ok = p.directives(false); !ok {
			return Selection{}, err, false
		}
		if selection.Selections, err, ok = p.selectionSet(); !ok {
			return Selection{}, err, false
		}
		return selection, "", true
	}
	if selection.Name, err, ok = p.name(); !ok {
		return Selection{}, err, false
	}
	aliased, err, ok := p.accept(TokenKindColon)
	if !ok {
		return Selection{}, err, false
	}
	if aliased {
		selection.Alias = selection.Name
		if selection.Name, err, ok = p.name(); !ok {
			return Selection{}, err, false
		}
	}
	if selection.Arguments, err, ok = p.arguments(false); !ok {
		return Selection{}, err, false
	}
	if selection.Directives, err, ok = p.directives(false); !ok {
		return Selection{}, err, false
	}
	if p.peek(TokenKindBraceOpen) {
		if selection.Selections, err, ok = p.selectionSet(); !ok {
			return Selection{}, err, false
		}
	}
	return selection, "", true
}

func definitionKind(keyword Sym) (Kind, bool) {
	switch keyword {
	case Schema:
		return KindSchema, true
	case ScalarKeyword:
		return KindScalar, true
	case TypeKeyword:
		return KindObject, true
	case InterfaceKeyword:
		return KindInterface, true
	case UnionKeyword:
		return KindUnion, true
	case EnumKeyword:
		return KindEnum, true
	case InputKeyword:
		return KindInput, true
	case DirectiveKeyword:
		return KindDirective, true
	default:
		return 0, false
	}
}

func isDirectiveLocation(name string) bool {
	switch name {
	case "QUERY",
		"MUTATION",
		"SUBSCRIPTION",
		"FIELD",
		"FRAGMENT_DEFINITION",
		"FRAGMENT_SPREAD",
		"INLINE_FRAGMENT",
		"VARIABLE_DEFINITION",
		"SCHEMA",
		"SCALAR",
		"OBJECT",
		"FIELD_DEFINITION",
		"ARGUMENT_DEFINITION",
		"INTERFACE",
		"UNION",
		"ENUM",
		"ENUM_VALUE",
		"INPUT_OBJECT",
		"INPUT_FIELD_DEFINITION":
		return true
	}
	return false
}
