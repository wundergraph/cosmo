//! Contracts: variants of a graph that hide what has certain tags, or what lacks them.
use merge::model::{Extras, Supergraph};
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

fn has_tag(extras: Option<&Extras>, wanted: &[Sym]) -> bool {
    extras.is_some_and(|extras| extras.tags.iter().any(|(tag, _)| wanted.contains(tag)))
}

struct Contract<'a> {
    graph: &'a Supergraph,
    marks: Marks,
}

/// Includes first, then excludes.
pub fn mark(graph: &Supergraph, include: &[Sym], exclude: &[Sym]) -> Marks {
    let mut contract = Contract { graph, marks: Marks { is_contract: true, ..Marks::default() } };
    if !include.is_empty() {
        contract.include(include);
    }
    if !exclude.is_empty() {
        contract.exclude(exclude);
    }
    contract.marks
}

impl Contract<'_> {
    fn hide_type(&mut self, position: usize) {
        self.marks.types.insert(position);
        self.marks.is_contract_effective = true;
    }

    fn hide_child(&mut self, kind: Kind, child: u32) {
        let positions = match kind {
            Kind::Enum => &mut self.marks.values,
            Kind::Input => &mut self.marks.inputs,
            _ => &mut self.marks.fields,
        };
        positions.insert(child as usize);
        self.marks.is_contract_effective = true;
    }

    fn is_child_hidden(&self, kind: Kind, child: u32) -> bool {
        let position = child as usize;
        match kind {
            Kind::Enum => self.graph.values[position].is_inaccessible || self.marks.values.contains(position),
            Kind::Input => self.graph.inputs[position].is_inaccessible || self.marks.inputs.contains(position),
            _ => self.graph.fields[position].is_inaccessible || self.marks.fields.contains(position),
        }
    }

    fn extras_of_child(&self, kind: Kind, child: u32) -> Option<&Extras> {
        let extras = match kind {
            Kind::Enum => self.graph.values[child as usize].extras,
            Kind::Input => self.graph.inputs[child as usize].extras,
            _ => self.graph.fields[child as usize].extras,
        };
        self.graph.extras_of(extras)
    }

    /// Whether the child or one of its arguments has a tag.
    fn is_tagged(&self, kind: Kind, child: u32) -> bool {
        let has_tags = |extras: Option<&Extras>| extras.is_some_and(|extras| !extras.tags.is_empty());
        if has_tags(self.extras_of_child(kind, child)) {
            return true;
        }
        (kind == Kind::Object || kind == Kind::Interface)
            && self.graph.fields[child as usize]
                .arguments
                .iter()
                .any(|argument| has_tags(self.extras_of_child(Kind::Input, *argument)))
    }

    /// Hides all types and children without one of the tags.
    fn include(&mut self, wanted: &[Sym]) {
        for position in 0..self.graph.types.len() {
            let merged = &self.graph.types[position];
            let kind = merged.kind;
            if merged.is_inaccessible || has_tag(self.graph.extras_of(merged.extras), wanted) {
                continue;
            }
            if !merged.children.iter().any(|child| self.is_tagged(kind, *child)) {
                self.hide_type(position);
                continue;
            }
            let mut has_visible_child = false;
            for child in &merged.children {
                if self.is_child_hidden(kind, *child) {
                    continue;
                }
                if has_tag(self.extras_of_child(kind, *child), wanted) {
                    has_visible_child = true;
                } else {
                    self.hide_child(kind, *child);
                }
            }
            if !has_visible_child {
                self.hide_type(position);
            }
        }
    }

    /// Hides all types, children and arguments with one of the tags.
    fn exclude(&mut self, unwanted: &[Sym]) {
        for position in 0..self.graph.types.len() {
            let merged = &self.graph.types[position];
            let kind = merged.kind;
            if merged.is_inaccessible || self.marks.types.contains(position) {
                continue;
            }
            if has_tag(self.graph.extras_of(merged.extras), unwanted) {
                self.hide_type(position);
                continue;
            }
            let mut visible = merged.children.len();
            let mut has_tags = false;
            for child in &merged.children {
                if !self.is_tagged(kind, *child) {
                    continue;
                }
                has_tags = true;
                if self.is_child_hidden(kind, *child) {
                    visible -= 1;
                } else if has_tag(self.extras_of_child(kind, *child), unwanted) {
                    self.hide_child(kind, *child);
                    visible -= 1;
                } else if kind == Kind::Object || kind == Kind::Interface {
                    for argument in &self.graph.fields[*child as usize].arguments {
                        if !self.is_child_hidden(Kind::Input, *argument)
                            && has_tag(self.extras_of_child(Kind::Input, *argument), unwanted)
                        {
                            self.hide_child(Kind::Input, *argument);
                        }
                    }
                }
            }
            if has_tags && visible == 0 {
                self.hide_type(position);
            }
        }
    }
}
