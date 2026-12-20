//! Reads files of GraphQL separated by a zero byte and prints each one again, or its syntax error.
use std::io::{Read, Write};
use syntax::ast::Ast;
use syntax::interner::Interner;
use syntax::parser::parse;
use syntax::printer::Printer;

fn main() {
    let mut input = String::new();
    std::io::stdin().read_to_string(&mut input).unwrap();
    let mut interner = Interner::new();
    let mut ast = Ast::new();
    let mut output = String::new();
    for source in input.split('\0') {
        match parse(source, &mut interner, &mut ast) {
            Ok(span) => {
                let mut printer = Printer::new(&ast, &interner);
                printer.definitions(&ast.definitions[span.indices()]);
                output.push_str(&printer.output);
            }
            Err(message) => output.push_str(&format!("Syntax Error: {message}")),
        }
        output.push('\0');
    }
    std::io::stdout().write_all(output.as_bytes()).unwrap();
}
