//! Parses GraphQL documents into an `Ast`. The grammar and the error messages are those of graphql-js 16.
use crate::ast::*;
use crate::interner::{Interner, Sym};
use crate::lexer::{Lexer, Token, TokenKind, describe};
use crate::names;

/// Appends the definitions of `source` to `ast` and returns their range.
pub fn parse(source: &str, interner: &mut Interner, ast: &mut Ast) -> Result<Span, String> {
    let mut parser = Parser {
        lexer: Lexer::new(source),
        token: Token { kind: TokenKind::End, text: names::EMPTY },
        ahead: None,
        interner,
        ast,
        arguments: Vec::new(),
        items: Vec::new(),
        members: Vec::new(),
        selections: Vec::new(),
    };
    let start = parser.ast.definitions.len() as u32;
    parser.advance()?;
    loop {
        let definition = parser.definition()?;
        parser.ast.definitions.push(definition);
        if parser.token.kind == TokenKind::End {
            return Ok(Span { start, end: parser.ast.definitions.len() as u32 });
        }
    }
}

struct Parser<'a> {
    lexer: Lexer<'a>,
    token: Token,
    ahead: Option<Token>,
    interner: &'a mut Interner,
    ast: &'a mut Ast,
    // Lists that aren't complete yet. A list moves to the tree at its end, so that nested lists come first
    // and every list is contiguous.
    arguments: Vec<Argument>,
    items: Vec<Value>,
    members: Vec<Member>,
    selections: Vec<Selection>,
}

fn complete<T: Copy>(pending: &mut Vec<T>, start: usize, target: &mut Vec<T>) -> Span {
    let first = target.len() as u32;
    target.extend_from_slice(&pending[start..]);
    pending.truncate(start);
    Span { start: first, end: target.len() as u32 }
}

impl Parser<'_> {
    fn advance(&mut self) -> Result<(), String> {
        self.token = match self.ahead.take() {
            Some(token) => token,
            None => self.lexer.next(self.interner)?,
        };
        Ok(())
    }

    fn look_ahead(&mut self) -> Result<Token, String> {
        if let Some(token) = self.ahead {
            return Ok(token);
        }
        let token = self.lexer.next(self.interner)?;
        self.ahead = Some(token);
        Ok(token)
    }

    fn unexpected(&self, token: Token) -> String {
        format!("Unexpected {}.", describe(token, self.interner))
    }

    fn peek(&self, kind: TokenKind) -> bool {
        self.token.kind == kind
    }

    fn expect(&mut self, kind: TokenKind) -> Result<Token, String> {
        let token = self.token;
        if token.kind != kind {
            return Err(format!("Expected {}, found {}.", kind.label(), describe(token, self.interner)));
        }
        self.advance()?;
        Ok(token)
    }

    fn accept(&mut self, kind: TokenKind) -> Result<bool, String> {
        if self.token.kind != kind {
            return Ok(false);
        }
        self.advance()?;
        Ok(true)
    }

    fn expect_keyword(&mut self, keyword: Sym) -> Result<(), String> {
        if self.accept_keyword(keyword)? {
            return Ok(());
        }
        Err(format!("Expected \"{}\", found {}.", self.interner.text(keyword), describe(self.token, self.interner)))
    }

    fn accept_keyword(&mut self, keyword: Sym) -> Result<bool, String> {
        if self.token.kind != TokenKind::Name || self.token.text != keyword {
            return Ok(false);
        }
        self.advance()?;
        Ok(true)
    }

    fn name(&mut self) -> Result<Sym, String> {
        Ok(self.expect(TokenKind::Name)?.text)
    }

    fn definition(&mut self) -> Result<Definition, String> {
        if self.peek(TokenKind::BraceOpen) {
            return self.operation();
        }
        let has_description = self.peek(TokenKind::String) || self.peek(TokenKind::BlockString);
        let keyword = if has_description { self.look_ahead()? } else { self.token };
        if keyword.kind != TokenKind::Name {
            return Err(self.unexpected(keyword));
        }
        if let Some(kind) = definition_kind(keyword.text) {
            return self.type_system_definition(kind);
        }
        if has_description {
            return Err(String::from(
                "Unexpected description, descriptions are supported only on type definitions.",
            ));
        }
        match keyword.text {
            names::QUERY_KEYWORD | names::MUTATION_KEYWORD | names::SUBSCRIPTION_KEYWORD => self.operation(),
            names::FRAGMENT_KEYWORD => self.fragment_definition(),
            names::EXTEND_KEYWORD => {
                let extended = self.look_ahead()?;
                let kind = if extended.kind == TokenKind::Name { definition_kind(extended.text) } else { None };
                match kind {
                    Some(kind) if kind != Kind::Directive => self.extension(kind),
                    _ => Err(self.unexpected(extended)),
                }
            }
            _ => Err(self.unexpected(keyword)),
        }
    }

    fn description(&mut self) -> Result<Description, String> {
        let token = self.token;
        match token.kind {
            TokenKind::String => {
                self.advance()?;
                Ok(Description::String(token.text))
            }
            TokenKind::BlockString => {
                self.advance()?;
                Ok(Description::Block(token.text))
            }
            _ => Ok(Description::Absent),
        }
    }

    fn type_system_definition(&mut self, kind: Kind) -> Result<Definition, String> {
        let mut definition = Definition::new(kind);
        definition.description = self.description()?;
        self.advance()?;
        match kind {
            Kind::Schema => {
                definition.directives = self.directives(true)?;
                self.expect(TokenKind::BraceOpen)?;
                definition.members = self.operation_types()?;
            }
            Kind::Directive => {
                self.expect(TokenKind::At)?;
                definition.name = self.name()?;
                definition.members = self.argument_definitions()?;
                definition.is_repeatable = self.accept_keyword(names::REPEATABLE_KEYWORD)?;
                self.expect_keyword(names::ON_KEYWORD)?;
                definition.names = self.directive_locations()?;
            }
            _ => self.type_body(&mut definition)?,
        }
        definition.known = self.ast.known_directives(definition.directives);
        Ok(definition)
    }

    fn extension(&mut self, kind: Kind) -> Result<Definition, String> {
        let mut definition = Definition::new(kind);
        definition.is_extension = true;
        self.advance()?;
        self.advance()?;
        if kind == Kind::Schema {
            definition.directives = self.directives(true)?;
            if self.accept(TokenKind::BraceOpen)? {
                definition.members = self.operation_types()?;
            }
        } else {
            self.type_body(&mut definition)?;
        }
        definition.known = self.ast.known_directives(definition.directives);
        if definition.directives.is_empty() && definition.members.is_empty() && definition.names.is_empty() {
            return Err(self.unexpected(self.token));
        }
        Ok(definition)
    }

    /// What follows the keyword of a type definition or extension.
    fn type_body(&mut self, definition: &mut Definition) -> Result<(), String> {
        definition.name = self.name()?;
        if (definition.kind == Kind::Object || definition.kind == Kind::Interface)
            && self.accept_keyword(names::IMPLEMENTS_KEYWORD)?
        {
            definition.names = self.delimited_names(TokenKind::Ampersand)?;
        }
        definition.directives = self.directives(true)?;
        match definition.kind {
            Kind::Union => {
                if self.accept(TokenKind::Equals)? {
                    definition.names = self.delimited_names(TokenKind::Pipe)?;
                }
            }
            Kind::Object | Kind::Interface | Kind::Enum | Kind::Input => {
                if self.accept(TokenKind::BraceOpen)? {
                    let start = self.members.len();
                    loop {
                        let member = match definition.kind {
                            Kind::Enum => self.enum_value()?,
                            Kind::Input => self.input_value()?,
                            _ => self.field()?,
                        };
                        self.members.push(member);
                        if self.accept(TokenKind::BraceClose)? {
                            break;
                        }
                    }
                    let is_composite = definition.kind == Kind::Object || definition.kind == Kind::Interface;
                    let target = if is_composite { &mut self.ast.fields } else { &mut self.ast.members };
                    definition.members = complete(&mut self.members, start, target);
                }
            }
            _ => {}
        }
        Ok(())
    }

    fn delimited_names(&mut self, delimiter: TokenKind) -> Result<Span, String> {
        let start = self.ast.names.len() as u32;
        self.accept(delimiter)?;
        loop {
            let name = self.name()?;
            self.ast.names.push(name);
            if !self.accept(delimiter)? {
                return Ok(Span { start, end: self.ast.names.len() as u32 });
            }
        }
    }

    fn directive_locations(&mut self) -> Result<Span, String> {
        let start = self.ast.names.len() as u32;
        self.accept(TokenKind::Pipe)?;
        loop {
            let token = self.token;
            let name = self.name()?;
            if !is_directive_location(self.interner.text(name)) {
                return Err(self.unexpected(token));
            }
            self.ast.names.push(name);
            if !self.accept(TokenKind::Pipe)? {
                return Ok(Span { start, end: self.ast.names.len() as u32 });
            }
        }
    }

    fn operation_types(&mut self) -> Result<Span, String> {
        let start = self.members.len();
        loop {
            let operation = self.operation_type()?;
            self.expect(TokenKind::Colon)?;
            let root_type = self.name()?;
            self.members.push(Member {
                description: Description::Absent,
                name: operation,
                of_type: Type::named(root_type),
                default: Value::Absent,
                arguments: Span::EMPTY,
                directives: Span::EMPTY,
                known: 0,
            });
            if self.accept(TokenKind::BraceClose)? {
                return Ok(complete(&mut self.members, start, &mut self.ast.members));
            }
        }
    }

    fn operation_type(&mut self) -> Result<Sym, String> {
        let token = self.expect(TokenKind::Name)?;
        match token.text {
            names::QUERY_KEYWORD | names::MUTATION_KEYWORD | names::SUBSCRIPTION_KEYWORD => Ok(token.text),
            _ => Err(self.unexpected(token)),
        }
    }

    fn field(&mut self) -> Result<Member, String> {
        let description = self.description()?;
        let name = self.name()?;
        let arguments = self.argument_definitions()?;
        self.expect(TokenKind::Colon)?;
        let of_type = self.type_reference()?;
        let directives = self.directives(true)?;
        let known = self.ast.known_directives(directives);
        Ok(Member { description, name, of_type, default: Value::Absent, arguments, directives, known })
    }

    fn argument_definitions(&mut self) -> Result<Span, String> {
        if !self.accept(TokenKind::ParenOpen)? {
            return Ok(Span::EMPTY);
        }
        let start = self.members.len();
        loop {
            let member = self.input_value()?;
            self.members.push(member);
            if self.accept(TokenKind::ParenClose)? {
                return Ok(complete(&mut self.members, start, &mut self.ast.members));
            }
        }
    }

    fn input_value(&mut self) -> Result<Member, String> {
        let description = self.description()?;
        let name = self.name()?;
        self.expect(TokenKind::Colon)?;
        let of_type = self.type_reference()?;
        let default = if self.accept(TokenKind::Equals)? { self.value(true)? } else { Value::Absent };
        let directives = self.directives(true)?;
        let known = self.ast.known_directives(directives);
        Ok(Member { description, name, of_type, default, arguments: Span::EMPTY, directives, known })
    }

    fn enum_value(&mut self) -> Result<Member, String> {
        let description = self.description()?;
        let token = self.token;
        // A quoted "true" is no name either, but graphql-js checks the text alone and reports it as reserved.
        if token.text == names::TRUE_KEYWORD || token.text == names::FALSE_KEYWORD || token.text == names::NULL_KEYWORD {
            return Err(format!(
                "{} is reserved and cannot be used for an enum value.",
                describe(token, self.interner)
            ));
        }
        let name = self.name()?;
        let directives = self.directives(true)?;
        Ok(Member {
            description,
            name,
            of_type: Type::named(names::EMPTY),
            default: Value::Absent,
            arguments: Span::EMPTY,
            directives,
            known: self.ast.known_directives(directives),
        })
    }

    fn type_reference(&mut self) -> Result<Type, String> {
        if !self.accept(TokenKind::BracketOpen)? {
            let mut named = Type::named(self.name()?);
            if self.accept(TokenKind::Bang)? {
                named.required = 1;
            }
            return Ok(named);
        }
        let mut of_type = self.type_reference()?;
        self.expect(TokenKind::BracketClose)?;
        if of_type.lists >= 30 {
            of_type.too_deep = true;
        } else {
            of_type.lists += 1;
            of_type.required <<= 1;
        }
        if self.accept(TokenKind::Bang)? {
            of_type.required |= 1;
        }
        Ok(of_type)
    }

    fn directives(&mut self, is_constant: bool) -> Result<Span, String> {
        let start = self.ast.directives.len() as u32;
        while self.peek(TokenKind::At) {
            self.advance()?;
            let name = self.name()?;
            let arguments = self.arguments(is_constant)?;
            self.ast.directives.push(Directive { name, arguments });
        }
        Ok(Span { start, end: self.ast.directives.len() as u32 })
    }

    fn arguments(&mut self, is_constant: bool) -> Result<Span, String> {
        if !self.accept(TokenKind::ParenOpen)? {
            return Ok(Span::EMPTY);
        }
        let start = self.arguments.len();
        loop {
            self.argument(is_constant)?;
            if self.accept(TokenKind::ParenClose)? {
                return Ok(complete(&mut self.arguments, start, &mut self.ast.arguments));
            }
        }
    }

    fn argument(&mut self, is_constant: bool) -> Result<(), String> {
        let name = self.name()?;
        self.expect(TokenKind::Colon)?;
        let value = self.value(is_constant)?;
        self.arguments.push(Argument { name, value });
        Ok(())
    }

    fn value(&mut self, is_constant: bool) -> Result<Value, String> {
        let token = self.token;
        let value = match token.kind {
            TokenKind::BracketOpen => {
                self.advance()?;
                let start = self.items.len();
                while !self.accept(TokenKind::BracketClose)? {
                    let item = self.value(is_constant)?;
                    self.items.push(item);
                }
                return Ok(Value::List(complete(&mut self.items, start, &mut self.ast.items)));
            }
            TokenKind::BraceOpen => {
                self.advance()?;
                let start = self.arguments.len();
                while !self.accept(TokenKind::BraceClose)? {
                    self.argument(is_constant)?;
                }
                return Ok(Value::Object(complete(&mut self.arguments, start, &mut self.ast.arguments)));
            }
            TokenKind::Dollar => {
                self.advance()?;
                if !is_constant {
                    return Ok(Value::Variable(self.name()?));
                }
                if self.token.kind == TokenKind::Name {
                    return Err(format!(
                        "Unexpected variable \"${}\" in constant value.",
                        self.interner.text(self.token.text)
                    ));
                }
                return Err(self.unexpected(token));
            }
            TokenKind::Int => Value::Int(token.text),
            TokenKind::Float => Value::Float(token.text),
            TokenKind::String => Value::String(token.text),
            TokenKind::BlockString => Value::Block(token.text),
            TokenKind::Name => match token.text {
                names::TRUE_KEYWORD => Value::Boolean(true),
                names::FALSE_KEYWORD => Value::Boolean(false),
                names::NULL_KEYWORD => Value::Null,
                name => Value::Enum(name),
            },
            _ => return Err(self.unexpected(token)),
        };
        self.advance()?;
        Ok(value)
    }

    fn operation(&mut self) -> Result<Definition, String> {
        let mut definition = Definition::new(Kind::Operation);
        if !self.peek(TokenKind::BraceOpen) {
            self.operation_type()?;
            if self.peek(TokenKind::Name) {
                definition.name = self.name()?;
            }
            if self.accept(TokenKind::ParenOpen)? {
                loop {
                    self.variable_definition()?;
                    if self.accept(TokenKind::ParenClose)? {
                        break;
                    }
                }
            }
            definition.directives = self.directives(false)?;
        }
        definition.selections = self.selection_set()?;
        Ok(definition)
    }

    /// Composition has no use for variables, so only their syntax is checked.
    fn variable_definition(&mut self) -> Result<(), String> {
        self.expect(TokenKind::Dollar)?;
        self.name()?;
        self.expect(TokenKind::Colon)?;
        self.type_reference()?;
        if self.accept(TokenKind::Equals)? {
            self.value(true)?;
        }
        self.directives(true)?;
        Ok(())
    }

    fn fragment_definition(&mut self) -> Result<Definition, String> {
        let mut definition = Definition::new(Kind::Fragment);
        self.advance()?;
        definition.name = self.fragment_name()?;
        self.expect_keyword(names::ON_KEYWORD)?;
        self.name()?;
        definition.directives = self.directives(false)?;
        definition.selections = self.selection_set()?;
        Ok(definition)
    }

    fn fragment_name(&mut self) -> Result<Sym, String> {
        if self.token.text == names::ON_KEYWORD {
            return Err(self.unexpected(self.token));
        }
        self.name()
    }

    fn selection_set(&mut self) -> Result<Span, String> {
        self.expect(TokenKind::BraceOpen)?;
        let start = self.selections.len();
        loop {
            let selection = self.selection()?;
            self.selections.push(selection);
            if self.accept(TokenKind::BraceClose)? {
                return Ok(complete(&mut self.selections, start, &mut self.ast.selections));
            }
        }
    }

    fn selection(&mut self) -> Result<Selection, String> {
        let mut selection = Selection {
            kind: SelectionKind::Field,
            alias: names::EMPTY,
            name: names::EMPTY,
            arguments: Span::EMPTY,
            directives: Span::EMPTY,
            selections: Span::EMPTY,
        };
        if self.accept(TokenKind::Spread)? {
            let has_condition = self.accept_keyword(names::ON_KEYWORD)?;
            if !has_condition && self.peek(TokenKind::Name) {
                selection.kind = SelectionKind::FragmentSpread;
                selection.name = self.fragment_name()?;
                selection.directives = self.directives(false)?;
                return Ok(selection);
            }
            selection.kind = SelectionKind::InlineFragment;
            if has_condition {
                selection.name = self.name()?;
            }
            selection.directives = self.directives(false)?;
            selection.selections = self.selection_set()?;
            return Ok(selection);
        }
        selection.name = self.name()?;
        if self.accept(TokenKind::Colon)? {
            selection.alias = selection.name;
            selection.name = self.name()?;
        }
        selection.arguments = self.arguments(false)?;
        selection.directives = self.directives(false)?;
        if self.peek(TokenKind::BraceOpen) {
            selection.selections = self.selection_set()?;
        }
        Ok(selection)
    }
}

fn definition_kind(keyword: Sym) -> Option<Kind> {
    match keyword {
        names::SCHEMA => Some(Kind::Schema),
        names::SCALAR_KEYWORD => Some(Kind::Scalar),
        names::TYPE_KEYWORD => Some(Kind::Object),
        names::INTERFACE_KEYWORD => Some(Kind::Interface),
        names::UNION_KEYWORD => Some(Kind::Union),
        names::ENUM_KEYWORD => Some(Kind::Enum),
        names::INPUT_KEYWORD => Some(Kind::Input),
        names::DIRECTIVE_KEYWORD => Some(Kind::Directive),
        _ => None,
    }
}

fn is_directive_location(name: &str) -> bool {
    matches!(
        name,
        "QUERY"
            | "MUTATION"
            | "SUBSCRIPTION"
            | "FIELD"
            | "FRAGMENT_DEFINITION"
            | "FRAGMENT_SPREAD"
            | "INLINE_FRAGMENT"
            | "VARIABLE_DEFINITION"
            | "SCHEMA"
            | "SCALAR"
            | "OBJECT"
            | "FIELD_DEFINITION"
            | "ARGUMENT_DEFINITION"
            | "INTERFACE"
            | "UNION"
            | "ENUM"
            | "ENUM_VALUE"
            | "INPUT_OBJECT"
            | "INPUT_FIELD_DEFINITION"
    )
}
