//! Contracts: variants of a graph that hide what has certain tags, or what lacks them.
use ::contracts::{Child, Item, Part};
use merge::model::{MergedType, Supergraph};
use syntax::ast::Kind;
use syntax::interner::Sym;

/// A set of positions.
#[derive(Default)]
pub struct Positions {
    words: Vec<u64>,
}

impl Positions {
    pub fn contains(&self, position: usize) -> bool {
        self.words.get(position / 64).is_some_and(|word| word >> (position % 64) & 1 == 1)
    }

    pub fn insert(&mut self, position: usize) {
        if position / 64 >= self.words.len() {
            self.words.resize(position / 64 + 1, 0);
        }
        self.words[position / 64] |= 1 << (position % 64);
    }
}

/// What a contract hides, as positions in the merged graph.
#[derive(Default)]
pub struct Marks {
    pub is_contract: bool,
    /// The contract hides anything at all.
    pub is_contract_effective: bool,
    pub types: Positions,
    pub fields: Positions,
    pub inputs: Positions,
    pub values: Positions,
}

impl Marks {
    fn positions(&mut self, kind: Kind) -> &mut Positions {
        match kind {
            Kind::Enum => &mut self.values,
            Kind::Input => &mut self.inputs,
            _ => &mut self.fields,
        }
    }
}

struct Contract<'a> {
    graph: &'a Supergraph,
    include: &'a [Sym],
    exclude: &'a [Sym],
}

/// What a contract hides. The crate `contracts` decides that for each type, with a proof.
pub fn mark(graph: &Supergraph, include: &[Sym], exclude: &[Sym]) -> Marks {
    let contract = Contract { graph, include, exclude };
    let mut marks = Marks { is_contract: true, ..Marks::default() };
    for (position, merged) in graph.types.iter().enumerate() {
        if merged.is_inaccessible {
            continue;
        }
        let mut item = contract.read(merged);
        ::contracts::mark(&mut item, !include.is_empty(), !exclude.is_empty());
        if item.part.is_hidden {
            marks.types.insert(position);
            marks.is_contract_effective = true;
        }
        for (child, position) in item.children.iter().zip(&merged.children) {
            if child.part.is_hidden && !contract.is_child_inaccessible(merged.kind, *position) {
                marks.positions(merged.kind).insert(*position as usize);
                marks.is_contract_effective = true;
            }
            if child.arguments.is_empty() {
                continue;
            }
            for (argument, position) in child.arguments.iter().zip(&graph.fields[*position as usize].arguments) {
                if argument.is_hidden && !graph.inputs[*position as usize].is_inaccessible {
                    marks.inputs.insert(*position as usize);
                    marks.is_contract_effective = true;
                }
            }
        }
    }
    marks
}

impl Contract<'_> {
    fn read(&self, merged: &MergedType) -> Item {
        let mut children: Vec<Child> = Vec::with_capacity(merged.children.len());
        for child in &merged.children {
            let mut arguments: Vec<Part> = Vec::new();
            if merged.kind == Kind::Object || merged.kind == Kind::Interface {
                for argument in &self.graph.fields[*child as usize].arguments {
                    let input = &self.graph.inputs[*argument as usize];
                    arguments.push(self.part(input.is_inaccessible, input.extras));
                }
            }
            let is_inaccessible = self.is_child_inaccessible(merged.kind, *child);
            let part = self.part(is_inaccessible, self.extras_of_child(merged.kind, *child));
            children.push(Child { part, arguments });
        }
        Item { part: self.part(merged.is_inaccessible, merged.extras), children }
    }

    fn part(&self, is_inaccessible: bool, extras: u32) -> Part {
        let tags = self.graph.extras_of(extras).map(|extras| extras.tags.as_slice()).unwrap_or_default();
        Part {
            is_hidden: is_inaccessible,
            has_tags: !tags.is_empty(),
            is_included: tags.iter().any(|(tag, _)| self.include.contains(tag)),
            is_excluded: tags.iter().any(|(tag, _)| self.exclude.contains(tag)),
        }
    }

    fn is_child_inaccessible(&self, kind: Kind, child: u32) -> bool {
        match kind {
            Kind::Enum => self.graph.values[child as usize].is_inaccessible,
            Kind::Input => self.graph.inputs[child as usize].is_inaccessible,
            _ => self.graph.fields[child as usize].is_inaccessible,
        }
    }

    fn extras_of_child(&self, kind: Kind, child: u32) -> u32 {
        match kind {
            Kind::Enum => self.graph.values[child as usize].extras,
            Kind::Input => self.graph.inputs[child as usize].extras,
            _ => self.graph.fields[child as usize].extras,
        }
    }
}
