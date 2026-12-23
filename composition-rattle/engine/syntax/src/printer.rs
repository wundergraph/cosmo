//! Prints a tree as graphql-js does, straight into one buffer.
use crate::ast::*;
use crate::interner::{Interner, Sym};

pub struct Printer<'a> {
    pub ast: &'a Ast,
    pub interner: &'a Interner,
    pub output: String,
    /// What every line after the first starts with, also inside a block string.
    pub indent: &'static str,
}

/// Appends `text` as a quoted string.
pub fn print_string(output: &mut String, text: &str) {
    output.push('"');
    let mut start = 0;
    for (at, character) in text.char_indices() {
        let escape = match character {
            '"' => "\\\"",
            '\\' => "\\\\",
            '\n' => "\\n",
            '\r' => "\\r",
            '\t' => "\\t",
            '\u{8}' => "\\b",
            '\u{c}' => "\\f",
            '\0'..='\u{1f}' | '\u{7f}'..='\u{9f}' => "",
            _ => continue,
        };
        output.push_str(&text[start..at]);
        start = at + character.len_utf8();
        if escape.is_empty() {
            output.push_str(&format!("\\u{:04X}", character as u32));
        } else {
            output.push_str(escape);
        }
    }
    output.push_str(&text[start..]);
    output.push('"');
}

fn push_indented(output: &mut String, text: &str, indent: &str) {
    let mut start = 0;
    for (at, byte) in text.bytes().enumerate() {
        if byte == b'\n' {
            output.push_str(&text[start..at + 1]);
            output.push_str(indent);
            start = at + 1;
        }
    }
    output.push_str(&text[start..]);
}

fn starts_blank(text: &str) -> bool {
    text.starts_with(' ') || text.starts_with('\t')
}

/// Whether the text has more than 70 UTF-16 units, the length that JavaScript counts.
fn is_long(text: &str) -> bool {
    text.len() > 70 && (text.is_ascii() || text.encode_utf16().count() > 70)
}

/// Appends `text` as a block string, every further line after `indent`.
pub fn print_block_string(output: &mut String, text: &str, indent: &str) {
    let replaced;
    let escaped = if text.contains("\"\"\"") {
        replaced = text.replace("\"\"\"", "\\\"\"\"");
        replaced.as_str()
    } else {
        text
    };
    let is_single_line = !text.contains('\n') && !text.contains('\r');
    let mut needs_leading_line = false;
    if !is_single_line {
        let unified = escaped.replace("\r\n", "\n").replace('\r', "\n");
        needs_leading_line = unified.split('\n').skip(1).all(|line| line.is_empty() || starts_blank(line));
    }
    let ends_in_triple = escaped.ends_with("\\\"\"\"");
    let needs_trailing_line = (text.ends_with('"') && !ends_in_triple) || text.ends_with('\\');
    let has_several_lines =
        !is_single_line || is_long(text) || needs_trailing_line || needs_leading_line || ends_in_triple;
    output.push_str("\"\"\"");
    if (has_several_lines && !(is_single_line && starts_blank(text))) || needs_leading_line {
        output.push('\n');
        output.push_str(indent);
    }
    push_indented(output, escaped, indent);
    if has_several_lines {
        output.push('\n');
        output.push_str(indent);
    }
    output.push_str("\"\"\"");
}

impl<'a> Printer<'a> {
    pub fn new(ast: &'a Ast, interner: &'a Interner) -> Printer<'a> {
        Printer { ast, interner, output: String::new(), indent: "" }
    }

    /// Starts with room for a large text, which then doesn't have to be moved.
    pub fn roomy(ast: &'a Ast, interner: &'a Interner) -> Printer<'a> {
        Printer { ast, interner, output: String::with_capacity(1 << 19), indent: "" }
    }

    fn name(&mut self, name: Sym) {
        self.output.push_str(self.interner.text(name));
    }

    pub fn definitions(&mut self, definitions: &[Definition]) {
        for (index, definition) in definitions.iter().enumerate() {
            if index > 0 {
                self.output.push_str("\n\n");
            }
            self.definition(definition);
        }
    }

    /// A description and the line break after it. An empty quoted description still prints, as `""`.
    pub fn description(&mut self, description: Description) {
        match description {
            Description::Absent => return,
            Description::String(text) => print_string(&mut self.output, self.interner.text(text)),
            Description::Block(text) => print_block_string(&mut self.output, self.interner.text(text), self.indent),
        }
        self.output.push('\n');
        self.output.push_str(self.indent);
    }

    pub fn definition(&mut self, definition: &Definition) {
        self.description(definition.description);
        if definition.is_extension {
            self.output.push_str("extend ");
        }
        self.output.push_str(match definition.kind {
            Kind::Schema => "schema",
            Kind::Scalar => "scalar ",
            Kind::Object => "type ",
            Kind::Interface => "interface ",
            Kind::Union => "union ",
            Kind::Enum => "enum ",
            Kind::Input => "input ",
            Kind::Directive => "directive @",
            // These never reach a composed schema.
            Kind::Operation | Kind::Fragment => return,
        });
        self.name(definition.name);
        let ast = self.ast;
        let names = ast.names_of(definition.names);
        if definition.kind == Kind::Directive {
            self.argument_definitions(definition.members);
            if definition.is_repeatable {
                self.output.push_str(" repeatable");
            }
            self.output.push_str(" on ");
            self.joined_names(names, " | ");
            return;
        }
        if definition.kind != Kind::Union && !names.is_empty() {
            self.output.push_str(" implements ");
            self.joined_names(names, " & ");
        }
        self.directives(definition.directives);
        if definition.kind == Kind::Union && !names.is_empty() {
            self.output.push_str(" = ");
            self.joined_names(names, " | ");
        }
        if definition.members.is_empty() {
            return;
        }
        self.output.push_str(" {\n  ");
        self.indent = "  ";
        for (index, member) in ast.members_in(definition).iter().enumerate() {
            if index > 0 {
                self.output.push_str("\n  ");
            }
            self.member(member, definition.kind);
        }
        self.indent = "";
        self.output.push_str("\n}");
    }

    pub fn joined_names(&mut self, names: &[Sym], separator: &str) {
        for (index, name) in names.iter().enumerate() {
            if index > 0 {
                self.output.push_str(separator);
            }
            self.name(*name);
        }
    }

    /// A member of a definition of kind `parent`. An argument has the parent `Kind::Input`.
    pub fn member(&mut self, member: &Member, parent: Kind) {
        self.description(member.description);
        self.name(member.name);
        if parent != Kind::Enum {
            self.argument_definitions(member.arguments);
            self.output.push_str(": ");
            self.of_type(member.of_type);
            if member.default != Value::Absent {
                self.output.push_str(" = ");
                self.value(member.default);
            }
        }
        self.directives(member.directives);
    }

    pub fn argument_definitions(&mut self, arguments: Span) {
        if arguments.is_empty() {
            return;
        }
        let ast = self.ast;
        let members = ast.members_of(arguments);
        // Only a description can contain a line break, or a block string in a value.
        let start = self.output.len();
        self.output.push('(');
        for (index, member) in members.iter().enumerate() {
            if index > 0 {
                self.output.push_str(", ");
            }
            self.member(member, Kind::Input);
        }
        self.output.push(')');
        if !self.output[start..].contains('\n') {
            return;
        }
        self.output.truncate(start);
        let outer = self.indent;
        self.indent = if outer.is_empty() { "  " } else { "    " };
        self.output.push_str("(\n");
        for (index, member) in members.iter().enumerate() {
            if index > 0 {
                self.output.push('\n');
            }
            self.output.push_str(self.indent);
            self.member(member, Kind::Input);
        }
        self.indent = outer;
        self.output.push('\n');
        self.output.push_str(outer);
        self.output.push(')');
    }

    pub fn of_type(&mut self, of_type: Type) {
        print_type(&mut self.output, of_type, self.interner);
    }

    pub fn directives(&mut self, directives: Span) {
        let ast = self.ast;
        for directive in ast.directives_of(directives) {
            self.output.push(' ');
            self.directive(directive);
        }
    }

    pub fn directive(&mut self, directive: &Directive) {
        self.output.push('@');
        self.name(directive.name);
        if !directive.arguments.is_empty() {
            self.output.push('(');
            self.arguments(directive.arguments);
            self.output.push(')');
        }
    }

    pub fn arguments(&mut self, arguments: Span) {
        let ast = self.ast;
        for (index, argument) in ast.arguments_of(arguments).iter().enumerate() {
            if index > 0 {
                self.output.push_str(", ");
            }
            self.name(argument.name);
            self.output.push_str(": ");
            self.value(argument.value);
        }
    }

    pub fn value(&mut self, value: Value) {
        match value {
            Value::Absent => {}
            Value::Null => self.output.push_str("null"),
            Value::Boolean(true) => self.output.push_str("true"),
            Value::Boolean(false) => self.output.push_str("false"),
            Value::Int(text) | Value::Float(text) | Value::Enum(text) => self.name(text),
            Value::Variable(name) => {
                self.output.push('$');
                self.name(name);
            }
            Value::String(text) => print_string(&mut self.output, self.interner.text(text)),
            Value::Block(text) => print_block_string(&mut self.output, self.interner.text(text), self.indent),
            Value::List(items) => {
                self.output.push('[');
                let ast = self.ast;
                for (index, item) in ast.items_of(items).iter().enumerate() {
                    if index > 0 {
                        self.output.push_str(", ");
                    }
                    self.value(*item);
                }
                self.output.push(']');
            }
            Value::Object(fields) => {
                self.output.push('{');
                self.arguments(fields);
                self.output.push('}');
            }
        }
    }
}

pub fn print_type(output: &mut String, of_type: Type, interner: &Interner) {
    for _ in 0..of_type.lists {
        output.push('[');
    }
    output.push_str(interner.text(of_type.name));
    let mut level = of_type.lists as u32;
    loop {
        if of_type.required >> level & 1 == 1 {
            output.push('!');
        }
        if level == 0 {
            return;
        }
        level -= 1;
        output.push(']');
    }
}
