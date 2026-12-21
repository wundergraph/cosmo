//! `compose <calls.jsonl> [results.jsonl]` answers every line of the first file with a line of JSON.
use std::fs::File;
use std::io::{BufRead, BufReader, Write};

use compose::{Composition, ContractInput, Failure, Federation, FederationOptions};
use interchange::call::{Call, CallKind, read_call};
use interchange::federation::{write_composition, write_failure};
use interchange::json::Writer;
use interchange::subgraphs::{write_subgraph, write_warnings};
use messages::errors::subgraph_invalid_syntax_error;
use normalize::{Options, Workspace, normalize};
use syntax::interner::Sym;
use syntax::names;
use syntax::parser::parse;

fn run_normalize(call: &Call, writer: &mut Writer) {
    let mut workspace = Workspace::new();
    let source = &call.subgraphs[0];
    let mut sdl = String::new();
    source.sdl.decode(&mut sdl);
    let name = match &source.name {
        Some(name) => workspace.names.intern(name),
        None => names::NOT_APPLICABLE,
    };
    let options = Options { ignore_external_keys: call.ignore_external_keys };
    let definitions = match parse(&sdl, &mut workspace.names, &mut workspace.ast) {
        Ok(definitions) => definitions,
        Err(error) => {
            let error = subgraph_invalid_syntax_error(&["Syntax Error: ", &error].concat());
            write_failure(writer, &workspace.names, &[error], &[]);
            return;
        }
    };
    let normalized = normalize(&mut workspace, name, definitions, options);
    if !normalized.errors.is_empty() {
        write_failure(writer, &workspace.names, &normalized.errors, &normalized.warnings);
        return;
    }
    write_subgraph(writer, &workspace.names, &workspace.schemas, &normalized.subgraph);
    writer.key("success");
    writer.boolean(true);
    writer.key("warnings");
    write_warnings(writer, &workspace.names, &normalized.warnings);
}

/// Writes the fields of a result within an object that is already open.
fn write_result(
    writer: &mut Writer,
    workspace: &Workspace,
    federation: &Federation,
    result: &Result<Composition, Failure>,
) {
    match result {
        Ok(Composition { schemas, warnings }) => {
            write_composition(
                writer,
                &workspace.names,
                schemas,
                &federation.subgraphs,
                &workspace.schemas,
                warnings,
            );
        }
        Err(Failure { errors, warnings }) => write_failure(writer, &workspace.names, errors, warnings),
    }
}

/// A call whose subgraphs are merged, so that its text is no longer needed.
struct Merged {
    workspace: Workspace,
    kind: CallKind,
    options: FederationOptions,
    contracts: Vec<ContractInput>,
    federation: Result<Federation, Failure>,
}

fn merge(call: &Call) -> Merged {
    let mut workspace = Workspace::new();
    let mut subgraphs: Vec<Sym> = Vec::with_capacity(call.subgraphs.len());
    for source in &call.subgraphs {
        subgraphs.push(workspace.names.intern(source.name.as_deref().unwrap_or_default()));
    }
    let options = FederationOptions {
        ignore_external_keys: call.ignore_external_keys,
        disable_resolvability_validation: call.disable_resolvability_validation,
    };
    let mut contracts: Vec<ContractInput> = Vec::with_capacity(call.contracts.len());
    for contract in &call.contracts {
        let name = workspace.names.intern(&contract.name);
        let exclude = contract.exclude.iter().map(|tag| workspace.names.intern(tag)).collect();
        let include = contract.include.iter().map(|tag| workspace.names.intern(tag)).collect();
        contracts.push(ContractInput { name, exclude, include });
    }
    let read_sdl = |position: usize, sdl: &mut String| call.subgraphs[position].sdl.decode(sdl);
    let has_contracts = call.kind != CallKind::Federate;
    let federation = Federation::new(&mut workspace, &subgraphs, read_sdl, options, has_contracts);
    Merged { workspace, kind: call.kind, options, contracts, federation }
}

/// `room` is an empty string to print to.
fn run_federate(merged: &Merged, room: String, writer: &mut Writer) {
    let Merged { workspace, kind, options, contracts, federation } = merged;
    let federation = match federation {
        Ok(federation) => federation,
        Err(Failure { errors, warnings }) => {
            write_failure(writer, &workspace.names, errors, warnings);
            return;
        }
    };
    if let (CallKind::Contract, [contract]) = (*kind, contracts.as_slice()) {
        write_result(writer, workspace, federation, &federation.compose_contract(workspace, contract));
        return;
    }
    let result = federation.compose(workspace, *options, room);
    if *kind == CallKind::WithContracts && result.is_ok() {
        writer.key("contracts");
        writer.open('[');
        for contract in contracts {
            writer.open('{');
            writer.key("name");
            writer.string(workspace.names.text(contract.name));
            writer.key("result");
            writer.open('{');
            write_result(writer, workspace, federation, &federation.compose_contract(workspace, contract));
            writer.close('}');
            writer.close('}');
        }
        writer.close(']');
    }
    write_result(writer, workspace, federation, &result);
}

fn run(line: String, writer: &mut Writer) {
    writer.open('{');
    match read_call(&line) {
        Ok(call) if call.kind == CallKind::Normalize => run_normalize(&call, writer),
        Ok(call) => {
            let merged = merge(&call);
            drop(call);
            // The text's memory is used again, since the schema is about as long.
            let mut room = line;
            room.clear();
            run_federate(&merged, room, writer);
        }
        Err(error) => {
            writer.key("thrown");
            writer.string(&error);
        }
    }
    writer.close('}');
    writer.end_line();
}

/// Longer lines are read too, but grow as they are read.
const LONGEST_CALL: usize = 64 << 20;

fn main() {
    let arguments: Vec<String> = std::env::args().collect();
    let Some(input) = arguments.get(1) else {
        eprintln!("usage: compose <calls.jsonl> [results.jsonl]");
        std::process::exit(2);
    };
    let calls = match File::open(input) {
        Ok(calls) => calls,
        Err(error) => {
            eprintln!("{input}: {error}");
            std::process::exit(2);
        }
    };
    // Room for the longest line possible, since growing would copy it, but no more than a call can be.
    let mut unread = calls.metadata().map_or(0, |metadata| metadata.len() as usize);
    let mut calls = BufReader::new(calls);
    let target: Box<dyn Write> = match arguments.get(2) {
        Some(path) => Box::new(File::create(path).expect("the results file can be created")),
        None => Box::new(std::io::stdout()),
    };
    let mut writer = Writer::new(target);
    loop {
        let mut line: Vec<u8> = Vec::with_capacity(unread.min(LONGEST_CALL));
        let length = calls.read_until(b'\n', &mut line).expect("the calls can be read");
        if length == 0 {
            break;
        }
        unread = unread.saturating_sub(length);
        run(String::from_utf8(line).expect("the calls are UTF-8"), &mut writer);
    }
    writer.flush();
}
