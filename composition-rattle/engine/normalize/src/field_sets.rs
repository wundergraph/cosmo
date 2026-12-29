//! Parses field sets once per distinct text, whichever subgraph uses it.
use core::cmp::Ordering;

use subgraph::collections::SymMap;
use syntax::ast::{Argument, Ast, Kind, Selection, SelectionKind, Span};
use syntax::interner::{Interner, Sym};
use syntax::names;
use syntax::parser::parse;
use syntax::printer::Printer;

#[derive(Clone, Copy)]
pub struct FieldSet {
    /// Ranges of `Ast::selections`.
    pub written: Span,
    pub sorted: Span,
    /// The sorted field set on one line.
    pub normalized: Sym,
}

#[derive(Default)]
pub struct FieldSets {
    parsed: SymMap<Result<FieldSet, String>>,
}

impl FieldSets {
    /// Fails with the message of the syntax error.
    pub fn parse(&mut self, raw: Sym, interner: &mut Interner, ast: &mut Ast) -> Result<FieldSet, String> {
        if let Some(parsed) = self.parsed.get(raw) {
            return parsed.clone();
        }
        let parsed = parse_field_set(raw, interner, ast);
        self.parsed.push(raw, parsed.clone());
        parsed
    }
}

fn parse_field_set(raw: Sym, interner: &mut Interner, ast: &mut Ast) -> Result<FieldSet, String> {
    let source = ["{", interner.text(raw), "}"].concat();
    let definitions = match parse(&source, interner, ast) {
        Ok(definitions) => definitions,
        Err(error) => return Err(["Syntax Error: ", &error].concat()),
    };
    let first = ast.definitions[definitions.start as usize];
    if definitions.len() != 1 || first.kind != Kind::Operation {
        // Braces that close the field set early and open another definition.
        return Err(String::from("Syntax Error: Expected <EOF>, found \"{\"."));
    }
    let sorted = sort_selections(first.selections, interner, ast);
    let mut text = String::new();
    print_selections(&mut text, sorted, interner, ast);
    Ok(FieldSet { written: first.selections, sorted, normalized: interner.intern(&text) })
}

fn sort_selections(written: Span, interner: &Interner, ast: &mut Ast) -> Span {
    let mut selections: Vec<Selection> = ast.selections_of(written).to_vec();
    for selection in selections.iter_mut() {
        if !selection.selections.is_empty() {
            selection.selections = sort_selections(selection.selections, interner, ast);
        }
        if selection.arguments.len() > 1 && selection.kind == SelectionKind::Field {
            let mut arguments: Vec<Argument> = ast.arguments_of(selection.arguments).to_vec();
            arguments.sort_by(|first, second| compare_names(interner.text(first.name), interner.text(second.name)));
            let start = ast.arguments.len() as u32;
            ast.arguments.extend_from_slice(&arguments);
            selection.arguments = Span { start, end: ast.arguments.len() as u32 };
        }
    }
    selections.sort_by(|first, second| {
        let is_fragment = |selection: &Selection| selection.kind == SelectionKind::InlineFragment;
        match (is_fragment(first), is_fragment(second)) {
            (false, true) => Ordering::Less,
            (true, false) => Ordering::Greater,
            _ => compare_names(interner.text(first.name), interner.text(second.name)),
        }
    });
    let start = ast.selections.len() as u32;
    ast.selections.extend_from_slice(&selections);
    Span { start, end: ast.selections.len() as u32 }
}

/// The order of names in a dictionary: `_`, digits, letters. Upper case matters only between equal names,
/// where the lower case one comes first.
pub fn compare_names(first: &str, second: &str) -> Ordering {
    let (first, second) = (first.as_bytes(), second.as_bytes());
    let shared = first.len().min(second.len());
    for at in 0..shared {
        let order = weight(first[at]).cmp(&weight(second[at]));
        if order != Ordering::Equal {
            return order;
        }
    }
    if first.len() != second.len() {
        return first.len().cmp(&second.len());
    }
    for at in 0..shared {
        if first[at] != second[at] {
            return if first[at].is_ascii_lowercase() { Ordering::Less } else { Ordering::Greater };
        }
    }
    Ordering::Equal
}

fn weight(byte: u8) -> u8 {
    // In ASCII `_` follows the digits and the upper case letters.
    if byte == b'_' { 0 } else { byte.to_ascii_lowercase() }
}

fn print_selections(output: &mut String, selections: Span, interner: &Interner, ast: &Ast) {
    for (position, selection) in ast.selections_of(selections).iter().enumerate() {
        if position > 0 {
            output.push(' ');
        }
        print_selection(output, selection, interner, ast);
    }
}

fn print_selection(output: &mut String, selection: &Selection, interner: &Interner, ast: &Ast) {
    match selection.kind {
        SelectionKind::Field => {
            if selection.alias != names::EMPTY {
                output.push_str(interner.text(selection.alias));
                output.push_str(": ");
            }
            output.push_str(interner.text(selection.name));
        }
        SelectionKind::FragmentSpread => {
            output.push_str("...");
            output.push_str(interner.text(selection.name));
        }
        SelectionKind::InlineFragment => {
            output.push_str("...");
            if selection.name != names::EMPTY {
                output.push_str(" on ");
                output.push_str(interner.text(selection.name));
            }
        }
    }
    let mut printer = Printer::new(ast, interner);
    if !selection.arguments.is_empty() {
        printer.output.push('(');
        printer.arguments(selection.arguments);
        printer.output.push(')');
    }
    printer.directives(selection.directives);
    push_collapsed(output, &printer.output);
    if !selection.selections.is_empty() {
        output.push_str(" { ");
        print_selections(output, selection.selections, interner, ast);
        output.push_str(" }");
    }
}

/// Each run of white space becomes one space, also within strings.
fn push_collapsed(output: &mut String, text: &str) {
    let mut follows_space = false;
    for character in text.chars() {
        let is_space = subgraph::descriptions::is_space(character);
        if !is_space {
            output.push(character);
        } else if !follows_space {
            output.push(' ');
        }
        follows_space = is_space;
    }
}
