//! One request to the engine.
use crate::json::{Encoded, Read, Reader};

#[derive(Clone, Copy, PartialEq, Eq, Debug, Default)]
pub enum CallKind {
    #[default]
    Federate,
    Normalize,
    Contract,
    WithContracts,
}

#[derive(Debug, Default)]
pub struct SubgraphSource<'a> {
    /// `None` is a schema that does not belong to any graph.
    pub name: Option<String>,
    pub sdl: Encoded<'a>,
}

#[derive(Debug, Default)]
pub struct Contract {
    pub name: String,
    pub exclude: Vec<String>,
    pub include: Vec<String>,
}

#[derive(Debug, Default)]
pub struct Call<'a> {
    pub kind: CallKind,
    pub subgraphs: Vec<SubgraphSource<'a>>,
    /// The contract of a `Contract` call, and those of a `WithContracts` call.
    pub contracts: Vec<Contract>,
    pub ignore_external_keys: bool,
    pub disable_resolvability_validation: bool,
}

pub fn read_call(text: &str) -> Read<Call<'_>> {
    let mut reader = Reader::new(text);
    let mut call = Call::default();
    let mut contract: Option<Contract> = None;
    let mut is_first = true;
    while let Some(key) = reader.next_key(is_first)? {
        is_first = false;
        match key.as_str() {
            "kind" => {
                call.kind = match reader.string()?.as_str() {
                    "normalize" => CallKind::Normalize,
                    "contract" => CallKind::Contract,
                    "with-contracts" => CallKind::WithContracts,
                    _ => CallKind::Federate,
                }
            }
            "subgraphs" => {
                while reader.next_item(call.subgraphs.is_empty())? {
                    let subgraph = read_subgraph(&mut reader)?;
                    call.subgraphs.push(subgraph);
                }
            }
            "contract" => contract = Some(read_contract(&mut reader)?),
            "contracts" => {
                while reader.next_item(call.contracts.is_empty())? {
                    let contract = read_contract(&mut reader)?;
                    call.contracts.push(contract);
                }
            }
            "options" => read_options(&mut reader, &mut call)?,
            _ => reader.skip()?,
        }
    }
    reader.end()?;
    match call.kind {
        CallKind::Normalize if call.subgraphs.is_empty() => return Err("A normalize call needs a subgraph.".to_string()),
        CallKind::Contract => match contract {
            Some(contract) => call.contracts = vec![contract],
            None => return Err("A contract call needs a contract.".to_string()),
        },
        _ => {}
    }
    Ok(call)
}

fn read_options(reader: &mut Reader, call: &mut Call) -> Read<()> {
    let mut is_first = true;
    while let Some(key) = reader.next_key(is_first)? {
        is_first = false;
        match key.as_str() {
            "ignoreExternalKeys" => call.ignore_external_keys = reader.boolean()?,
            "disableResolvabilityValidation" => call.disable_resolvability_validation = reader.boolean()?,
            _ => reader.skip()?,
        }
    }
    Ok(())
}

fn read_subgraph<'a>(reader: &mut Reader<'a>) -> Read<SubgraphSource<'a>> {
    let mut subgraph = SubgraphSource::default();
    let mut is_first = true;
    while let Some(key) = reader.next_key(is_first)? {
        is_first = false;
        match key.as_str() {
            "name" => subgraph.name = reader.optional_string()?,
            "sdl" => subgraph.sdl = reader.encoded()?,
            _ => reader.skip()?,
        }
    }
    Ok(subgraph)
}

fn read_contract(reader: &mut Reader) -> Read<Contract> {
    let mut contract = Contract::default();
    let mut is_first = true;
    while let Some(key) = reader.next_key(is_first)? {
        is_first = false;
        match key.as_str() {
            "name" => contract.name = reader.string()?,
            "exclude" => contract.exclude = reader.strings()?,
            "include" => contract.include = reader.strings()?,
            _ => reader.skip()?,
        }
    }
    Ok(contract)
}
