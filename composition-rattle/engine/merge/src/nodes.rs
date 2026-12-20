//! What all declarations share: directives that reach the merged graph, and descriptions.
use subgraph::descriptions::configured;
use subgraph::model::has;
use subgraph::text::string_of;
use syntax::ast::{Description, Directive, Span};
use syntax::interner::{Interner, Sym};
use syntax::names;

use crate::Merger;
use crate::model::{Extras, NONE};

/// The built-in directives that the merged graph keeps.
pub const FEDERATED_DIRECTIVES: [Sym; 7] = [
    names::AUTHENTICATED,
    names::DEPRECATED,
    names::INACCESSIBLE,
    names::ONE_OF,
    names::REQUIRES_SCOPES,
    names::SEMANTIC_NON_NULL,
    names::TAG,
];

fn federated_bits() -> u64 {
    let mut bits = 0;
    for name in FEDERATED_DIRECTIVES {
        bits |= name.directive_bit();
    }
    bits
}

/// The length that JavaScript counts.
pub fn length(names: &Interner, text: Sym) -> usize {
    let text = names.text(text);
    if text.is_ascii() { text.len() } else { text.encode_utf16().count() }
}

fn text_of(description: Description) -> Option<Sym> {
    subgraph::descriptions::text_of(description)
}

impl Merger<'_> {
    pub fn extras(&mut self, position: &mut u32) -> &mut Extras {
        if *position == NONE {
            *position = self.out.extras.len() as u32;
            self.out.extras.push(Extras::default());
        }
        &mut self.out.extras[*position as usize]
    }

    /// Adds the directives of one subgraph. Returns whether `@inaccessible` is among them.
    pub fn merge_directives(&mut self, extras: &mut u32, directives: Span, known: u64) -> bool {
        if directives.is_empty() || (known & federated_bits() == 0 && self.out.directives.is_empty()) {
            return false;
        }
        for position in directives.indices() {
            let directive = self.ast.directives[position];
            let name = directive.name;
            let is_built_in = name.directive_bit() & federated_bits() != 0;
            if !is_built_in && !self.out.directives.contains(name) {
                continue;
            }
            if is_built_in && !self.out.used_directives.contains(&name) {
                self.out.used_directives.push(name);
            }
            match name {
                // The merged requirements decide what becomes of these.
                names::AUTHENTICATED | names::REQUIRES_SCOPES => {}
                names::DEPRECATED => {
                    let reason = self.ast.arguments_of(directive.arguments).first();
                    self.deprecate(extras, reason.and_then(|reason| string_of(reason.value)));
                }
                names::TAG => {
                    let tag = self.ast.arguments_of(directive.arguments).first();
                    if let Some(tag) = tag.and_then(|tag| string_of(tag.value)) {
                        self.add_tag(extras, tag, directive);
                    }
                }
                _ => self.add_directive(extras, directive, is_built_in),
            }
        }
        has(known, names::INACCESSIBLE)
    }

    fn deprecate(&mut self, extras: &mut u32, reason: Option<Sym>) {
        let position = {
            let extras = self.extras(extras);
            extras.is_deprecated = true;
            extras.deprecation
        };
        if let Some(reason) = reason {
            if length(self.names, position) < length(self.names, reason) {
                self.extras(extras).deprecation = reason;
            }
        }
    }

    fn add_tag(&mut self, extras: &mut u32, tag: Sym, directive: Directive) {
        self.out.has_tags = true;
        let tags = &mut self.extras(extras).tags;
        if !tags.iter().any(|(name, _)| *name == tag) {
            tags.push((tag, directive));
        }
    }

    fn add_directive(&mut self, extras: &mut u32, directive: Directive, is_unique: bool) {
        let directives = &mut self.extras(extras).directives;
        match directives.iter_mut().find(|(name, _)| *name == directive.name) {
            Some((_, uses)) => {
                if !is_unique {
                    uses.push(directive);
                }
            }
            None => directives.push((directive.name, vec![directive])),
        }
    }

    /// The description of the first subgraph, which may keep it to itself.
    pub fn first_description(
        &mut self,
        extras: &mut u32,
        subgraph: u32,
        directives: Span,
        known: u64,
        description: Description,
    ) -> Description {
        let Some(configured) = configured(self.ast, directives, known, description).description else {
            return description;
        };
        self.extras(extras).descriptions.push((subgraph, configured));
        if !configured.propagate {
            Description::Absent
        } else if configured.text == names::EMPTY {
            description
        } else {
            Description::Block(configured.text)
        }
    }

    /// The longest description wins, and the first one among equally long ones.
    pub fn longest_description(
        &mut self,
        extras: &mut u32,
        subgraph: u32,
        directives: Span,
        known: u64,
        existing: Description,
        incoming: Description,
    ) -> Description {
        let configured = configured(self.ast, directives, known, incoming).description;
        if let Some(configured) = configured {
            let descriptions = &mut self.extras(extras).descriptions;
            match descriptions.iter_mut().find(|(other, _)| *other == subgraph) {
                Some((_, existing)) => *existing = configured,
                None => descriptions.push((subgraph, configured)),
            }
        }
        let Some(text) = text_of(incoming) else {
            return existing;
        };
        if configured.is_some_and(|configured| !configured.propagate) {
            return existing;
        }
        match text_of(existing) {
            Some(longest) if length(self.names, longest) >= length(self.names, text) => existing,
            _ => Description::Block(text),
        }
    }

    pub fn mark_inaccessible(&mut self, coordinates: &str) {
        let coordinates = self.names.intern(coordinates);
        self.out.inaccessible.insert(coordinates);
    }
}
