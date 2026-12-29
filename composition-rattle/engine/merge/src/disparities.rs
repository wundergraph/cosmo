//! Shared fields whose subgraphs return different named types: an object in one,
//! and an interface or union that covers it in another.
use messages::composite::incompatible_federated_field_named_type_error;
use messages::errors;
use subgraph::collections::SymSet;
use subgraph::text::is_base_scalar;
use syntax::ast::Kind;
use syntax::interner::Sym;
use syntax::names;

use crate::Merger;

impl Merger<'_> {
    pub fn resolve_disparities(&mut self) {
        for position in 0..self.out.disparities.len() {
            if let Some(named_type) = self.resolve_disparity(position) {
                let field = self.out.disparities[position].field as usize;
                self.out.fields[field].of_type.name = named_type;
                self.out.output_types.insert(named_type);
            }
        }
    }

    fn report_disparity(&mut self, position: usize) {
        let disparity = &self.out.disparities[position];
        let mut subgraphs: Vec<(&str, Vec<&str>)> = Vec::new();
        for (index, name) in disparity.subgraphs.keys().iter().enumerate() {
            let mut listed: Vec<&str> = Vec::new();
            for subgraph in disparity.subgraphs.value_at(index) {
                listed.push(self.names.text(self.subgraphs[*subgraph as usize].name));
            }
            subgraphs.push((self.names.text(*name), listed));
        }
        let coordinates = self.out.field_coordinates(self.names, disparity.field);
        let error = incompatible_federated_field_named_type_error(&coordinates, &subgraphs);
        self.out.errors.push(error);
    }

    /// The abstract type that covers all the others.
    fn resolve_disparity(&mut self, position: usize) -> Option<Sym> {
        let returned = self.out.disparities[position].subgraphs.keys().to_vec();
        let mut interfaces: Vec<Sym> = Vec::new();
        let mut objects = SymSet::new();
        let mut union = names::EMPTY;
        for name in returned {
            if is_base_scalar(name) {
                self.report_disparity(position);
                break;
            }
            let Some(named) = self.types.get(name) else {
                let coordinates =
                    self.out.field_coordinates(self.names, self.out.disparities[position].field);
                self.out.errors.push(errors::unknown_named_type_error_message(&coordinates, self.names.text(name)));
                break;
            };
            match self.out.types[named].kind {
                Kind::Interface => interfaces.push(name),
                Kind::Object => {
                    objects.insert(name);
                    // Two subgraphs can't return the same data as different objects.
                    if objects.len() > 1 {
                        self.report_disparity(position);
                    }
                }
                Kind::Union if union == names::EMPTY => union = name,
                _ => self.report_disparity(position),
            }
        }
        let abstract_type = match (interfaces.is_empty(), union) {
            (true, names::EMPTY) => None,
            (true, union) => Some(union),
            (false, names::EMPTY) => self.mutual_interface(&interfaces),
            _ => None,
        };
        let covering = abstract_type.filter(|name| self.covers(*name, &objects));
        if covering.is_none() {
            self.report_disparity(position);
        }
        covering
    }

    /// The interface that all the other interfaces implement.
    fn mutual_interface(&self, interfaces: &[Sym]) -> Option<Sym> {
        interfaces.iter().copied().find(|candidate| {
            interfaces.iter().all(|other| {
                let position = self.types.get(*other);
                other == candidate
                    || position.is_some_and(|position| self.out.types[position].names.contains(*candidate))
            })
        })
    }

    fn covers(&self, abstract_type: Sym, objects: &SymSet) -> bool {
        let Some(concrete_types) = self.out.concrete_types.get(abstract_type) else {
            return false;
        };
        !concrete_types.is_empty() && objects.as_slice().iter().all(|object| concrete_types.contains(*object))
    }
}
