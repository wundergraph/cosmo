//! Descriptions and `@openfed__configureDescription`.
use syntax::ast::{Ast, Description, Span, Value};
use syntax::interner::{Interner, Sym};
use syntax::names;

use crate::model::{ConfiguredDescription, has};

/// Every description of a composed schema is a block string. Lines of a block string lose their indentation.
pub fn format(interner: &mut Interner, description: Description) -> Description {
    let Description::Block(symbol) = description else {
        return match description {
            Description::String(text) => Description::Block(text),
            _ => description,
        };
    };
    let text = interner.text(symbol);
    if !text.contains('\n') {
        return description;
    }
    let lines: Vec<&str> = text.split('\n').map(|line| line.trim_start_matches(is_space)).collect();
    let trimmed = lines.join("\n");
    Description::Block(interner.intern(&trimmed))
}

/// White space as ECMAScript's `trim` sees it.
pub fn is_space(character: char) -> bool {
    matches!(
        character,
        '\t' | '\n' | '\u{b}' | '\u{c}' | '\r' | ' ' | '\u{a0}' | '\u{1680}' | '\u{2000}'
            ..='\u{200a}' | '\u{2028}' | '\u{2029}' | '\u{202f}' | '\u{205f}' | '\u{3000}' | '\u{feff}'
    )
}

pub fn text_of(description: Description) -> Option<Sym> {
    match description {
        Description::Absent => None,
        Description::String(text) | Description::Block(text) => Some(text),
    }
}

pub struct Configured {
    pub description: Option<ConfiguredDescription>,
    /// Neither the node nor the directive has a description.
    pub is_missing: bool,
}

/// Reads the directive off a node. An invalid or repeated one configures nothing.
pub fn configured(ast: &Ast, directives: Span, known: u64, description: Description) -> Configured {
    let mut result = Configured { description: None, is_missing: false };
    if !has(known, names::CONFIGURE_DESCRIPTION) {
        return result;
    }
    let mut arguments = None;
    for directive in ast.directives_of(directives) {
        if directive.name != names::CONFIGURE_DESCRIPTION {
            continue;
        }
        if arguments.is_some() {
            return result;
        }
        arguments = Some(directive.arguments);
    }
    let Some(arguments) = arguments else {
        return result;
    };
    let mut configured = ConfiguredDescription { propagate: true, text: text_of(description).unwrap_or(names::EMPTY) };
    for argument in ast.arguments_of(arguments) {
        match (argument.name, argument.value) {
            (names::PROPAGATE, Value::Boolean(propagate)) => configured.propagate = propagate,
            (names::DESCRIPTION_OVERRIDE, Value::String(text) | Value::Block(text)) => configured.text = text,
            _ => return result,
        }
    }
    result.is_missing = description == Description::Absent && configured.text == names::EMPTY;
    result.description = Some(configured);
    result
}
